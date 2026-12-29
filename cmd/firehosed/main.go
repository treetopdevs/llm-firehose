// Command firehosed is the Agent Firehose capture engine: adapters,
// normalization, privacy redaction, spool writes, and the local API. It is
// the long-running daemon the desktop shell bundles as a sidecar; the
// firehose CLI and TUI are clients of it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"agentfirehose/internal/cli"
	"agentfirehose/internal/config"
	"agentfirehose/internal/host"
	"agentfirehose/internal/t3links"
)

const (
	defaultMemoryLimitBytes int64 = 256 << 20
	defaultGCPercent              = 50
)

// version is overridden at release time via -ldflags "-X main.version=...".
var version = "0.11.1"

// configureRuntimeGC applies conservative memory-limit and GC-target defaults
// for the long-running daemon while honoring explicit GOMEMLIMIT/GOGC overrides.
func configureRuntimeGC(getenv func(string) string) {
	if getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(defaultMemoryLimitBytes)
	}
	if getenv("GOGC") == "" {
		debug.SetGCPercent(defaultGCPercent)
	}
}

func validateLoopbackPprofAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid pprof address %q: %w", addr, err)
	}
	return validateLoopbackHost(host, addr)
}

func validateLoopbackPprofHost(hostHeader string) error {
	if hostHeader == "" {
		return fmt.Errorf("pprof Host header is required")
	}
	if host, _, err := net.SplitHostPort(hostHeader); err == nil {
		return validateLoopbackHost(host, hostHeader)
	}
	host := strings.TrimPrefix(strings.TrimSuffix(hostHeader, "]"), "[")
	return validateLoopbackHost(host, hostHeader)
}

func validateLoopbackHost(host, raw string) error {
	if host == "" {
		return fmt.Errorf("pprof address %q must bind a loopback host, not all interfaces", raw)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("pprof address %q must bind loopback (127.0.0.1, ::1, or localhost)", raw)
	}
	return nil
}

// startPprofServer starts an opt-in loopback-only net/http/pprof server on an
// isolated ServeMux and shuts it down cleanly when ctx is canceled.
func startPprofServer(ctx context.Context, addr string) (string, error) {
	if err := validateLoopbackPprofAddr(addr); err != nil {
		return "", err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	tcpAddr, ok := l.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
		_ = l.Close()
		return "", fmt.Errorf("pprof address %q resolved outside loopback", addr)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			http.Error(w, "cross-origin pprof requests are forbidden", http.StatusForbidden)
			return
		}
		if validateLoopbackPprofHost(r.Host) != nil {
			http.Error(w, "pprof requests must use a loopback Host", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "firehosed pprof:", err)
		}
	}()
	return l.Addr().String(), nil
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "t3-thread" {
		if len(os.Args) != 4 {
			os.Exit(2)
		}
		base := os.Getenv("T3CODE_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				os.Exit(1)
			}
			base = filepath.Join(home, ".t3")
		}
		fmt.Println(t3links.Lookup(base, os.Args[2], os.Args[3]))
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "hook-forward" {
		home, _ := os.UserHomeDir()
		cli.RunHookForwardCommand(home, os.Args[2:], os.Stdin, os.Stdout)
		return
	}
	configureRuntimeGC(os.Getenv)
	home, err := os.UserHomeDir()
	if err != nil {
		fatal(err)
	}
	cfg, err := config.Load(home)
	if err != nil {
		fatal(err)
	}
	fs := flag.NewFlagSet("firehosed", flag.ExitOnError)
	addr := fs.String("addr", cfg.DaemonAddr, "listen address for the local API")
	pprofAddr := fs.String("pprof-addr", "", "optional loopback listen address for net/http/pprof (e.g. 127.0.0.1:6060)")
	showVersion := fs.Bool("version", false, "print version and exit")
	fs.Parse(os.Args[1:])
	if *showVersion {
		fmt.Println("firehosed " + version)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *pprofAddr != "" {
		boundPprof, err := startPprofServer(ctx, *pprofAddr)
		if err != nil {
			fatal(err)
		}
		fmt.Fprintf(os.Stderr, "firehosed pprof listening on http://%s/debug/pprof/\n", boundPprof)
	}
	err = host.RunDaemon(ctx, cfg, home, version, *addr, func(bound string) {
		fmt.Fprintf(os.Stderr, "firehosed listening on %s (spool: %s)\n", bound, cfg.SpoolDir)
	})
	if err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "firehosed:", err)
	os.Exit(1)
}
