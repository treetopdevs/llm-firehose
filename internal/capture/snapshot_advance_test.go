package capture

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A day that closes while the engine runs must be checkpointed without a
// restart.
func TestEngineCheckpointsDaysClosedWhileRunning(t *testing.T) {
	dir, cacheDir := t.TempDir(), t.TempDir()
	writeDay := func(day int) {
		line := fmt.Sprintf(`{"schema_version":1,"id":"d%d","time":"2026-10-%02dT08:00:00Z","source":"generic","category":"meta","summary":"d"}`+"\n", day, day)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("2026-10-%02d.ndjson", day)), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for day := 1; day <= 3; day++ {
		writeDay(day)
	}
	engine, err := newEngine(Options{SpoolDir: dir, CacheDir: cacheDir, Policy: "balanced"}, engineSeams{snapshotInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx) }()
	defer func() { cancel(); <-done }()
	writeDay(4)
	// The deadline only bounds a broken engine; a working one passes on a tick.
	deadline := time.Now().Add(30 * time.Second)
	for {
		found, err := filepath.Glob(filepath.Join(cacheDir, "v4", "ckpt-000003-*.bin"))
		if err != nil {
			t.Fatal(err)
		}
		if len(found) == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no checkpoint for the three closed days")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
