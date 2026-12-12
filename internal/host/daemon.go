// Package host composes the Capture Engine with local user-facing adapters.
package host

import (
	"context"
	"path/filepath"
	"runtime"
	"runtime/debug"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/config"
	"agentfirehose/internal/daemon"
	"agentfirehose/internal/privacy"
)

// NewEngine constructs the shared local Capture Engine used by both hosts.
func NewEngine(cfg config.Config, home string) (*capture.Engine, error) {
	sources := capture.LocalSources(capture.LocalSourceOptions{
		CodexDir:       cfg.CodexDir,
		CodexStatePath: filepath.Join(home, ".agentfirehose", "state", "codex-cursors.json"),
		OwnershipPath:  filepath.Join(home, ".agentfirehose", "state", "engine.lock"),
	})
	return NewEngineWithSources(cfg, home, sources)
}

// NewEngineWithSources is NewEngine with an explicit Source set, so tests and
// embedders can avoid the production Sources.
func NewEngineWithSources(cfg config.Config, home string, sources []capture.Source) (*capture.Engine, error) {
	cacheDir := ""
	if home != "" {
		cacheDir = filepath.Join(home, ".agentfirehose", "state", "cache")
	}
	return capture.New(capture.Options{
		SpoolDir: cfg.SpoolDir,
		CacheDir: cacheDir,
		Policy:   privacy.ModeOrDefault(cfg.PrivacyMode),
		Sources:  sources,
	})
}

// RunDaemon runs one Capture Engine and its local HTTP adapter until
// cancellation. Neither binary reconstructs lifecycle ordering itself.
func RunDaemon(ctx context.Context, cfg config.Config, home, version, addr string, onReady func(string)) error {
	engine, err := NewEngine(cfg, home)
	if err != nil {
		return err
	}
	defer func() { _ = engine.Close() }()
	// Release transient startup scan/decode pages immediately back to the OS.
	runtime.GC()
	debug.FreeOSMemory()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	engineDone := make(chan error, 1)
	go func() { engineDone <- engine.Run(runCtx) }()

	server := daemon.New(engine, cfg, home, version)
	bound, serveDone, err := server.Serve(runCtx, addr)
	if err != nil {
		cancel()
		<-engineDone
		return err
	}
	if onReady != nil {
		onReady(bound)
	}
	select {
	case err := <-serveDone:
		cancel()
		<-engineDone
		return err
	case err := <-engineDone:
		cancel()
		<-serveDone
		return err
	}
}
