package main

import (
	"context"
	"net/http"
	"runtime/debug"
	"testing"
)

func TestConfigureRuntimeGCRespectsEnvOverrides(t *testing.T) {
	prevLimit := debug.SetMemoryLimit(-1)
	prevGC := debug.SetGCPercent(-1)
	t.Cleanup(func() {
		debug.SetMemoryLimit(prevLimit)
		debug.SetGCPercent(prevGC)
	})

	// With empty env, defaults apply.
	configureRuntimeGC(func(string) string { return "" })
	if got := debug.SetMemoryLimit(-1); got != defaultMemoryLimitBytes {
		t.Fatalf("memory limit = %d, want %d", got, defaultMemoryLimitBytes)
	}
	if got := debug.SetGCPercent(defaultGCPercent); got != defaultGCPercent {
		t.Fatalf("GOGC = %d, want %d", got, defaultGCPercent)
	}

	// With env set, configureRuntimeGC must leave caller's runtime settings intact.
	debug.SetMemoryLimit(512 << 20)
	debug.SetGCPercent(100)
	configureRuntimeGC(func(k string) string {
		if k == "GOMEMLIMIT" || k == "GOGC" {
			return "custom"
		}
		return ""
	})
	if got := debug.SetMemoryLimit(-1); got != 512<<20 {
		t.Fatalf("GOMEMLIMIT env override clobbered: got %d", got)
	}
	if got := debug.SetGCPercent(100); got != 100 {
		t.Fatalf("GOGC env override clobbered: got %d", got)
	}
}

func TestStartPprofServerLoopbackOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, err := startPprofServer(ctx, "0.0.0.0:0"); err == nil {
		t.Fatal("expected error for non-loopback pprof address")
	}

	addr, err := startPprofServer(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("startPprofServer loopback: %v", err)
	}
	resp, err := http.Get("http://" + addr + "/debug/pprof/")
	if err != nil {
		t.Fatalf("GET /debug/pprof/: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/debug/pprof/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://evil.example")
	crossResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cross-origin GET /debug/pprof/: %v", err)
	}
	crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", crossResp.StatusCode)
	}

	rebindReq, err := http.NewRequest(http.MethodGet, "http://"+addr+"/debug/pprof/", nil)
	if err != nil {
		t.Fatal(err)
	}
	rebindReq.Host = "rebind.evil.example:6060"
	rebindResp, err := http.DefaultClient.Do(rebindReq)
	if err != nil {
		t.Fatalf("DNS-rebind GET /debug/pprof/: %v", err)
	}
	rebindResp.Body.Close()
	if rebindResp.StatusCode != http.StatusForbidden {
		t.Fatalf("DNS-rebind Host status = %d, want 403", rebindResp.StatusCode)
	}
}
