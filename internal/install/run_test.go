package install

import (
	"errors"
	"os"
	"testing"

	"agentfirehose/internal/config"
)

func TestRunRejectsUnknownAdapter(t *testing.T) {
	_, err := Run(t.TempDir(), "emacs", Options{Bin: "firehose"})
	if !errors.Is(err, ErrUnknownAdapter) {
		t.Fatalf("err = %v, want ErrUnknownAdapter", err)
	}
}

func TestRunReportsWhatEachAdapterWrote(t *testing.T) {
	home := t.TempDir()
	out, err := Run(home, "opencode", Options{Bin: "firehose"})
	if err != nil {
		t.Fatalf("Run opencode: %v", err)
	}
	if out.Path == "" {
		t.Fatal("opencode outcome has no plugin path")
	}
	if _, err := os.Stat(out.Path); err != nil {
		t.Fatalf("plugin not written: %v", err)
	}
}

func TestRunClaudeOTelDefaultsTheDaemonAddress(t *testing.T) {
	home := t.TempDir()
	if _, err := Run(home, "claude-otel", Options{Bin: "firehose", Environ: []string{}}); err != nil {
		t.Fatalf("Run claude-otel: %v", err)
	}
	if !ClaudeOTelConfigured(home, config.DefaultDaemonAddr) {
		t.Fatal("empty DaemonAddr must fall back to the default daemon address")
	}
}

func TestAdaptersListsEveryRunnableAdapter(t *testing.T) {
	for _, a := range Adapters {
		if _, err := Run(t.TempDir(), a, Options{Bin: "firehose", Environ: []string{}}); errors.Is(err, ErrUnknownAdapter) {
			t.Errorf("Adapters lists %q but Run does not know it", a)
		}
	}
	if len(Adapters) != 5 {
		t.Errorf("Adapters = %v", Adapters)
	}
}
