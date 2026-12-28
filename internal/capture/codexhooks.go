package capture

import (
	"context"
	"slices"
	"time"

	"agentfirehose/internal/capture/internal/spool"
	"agentfirehose/internal/event"
)

// CodexHookActivity compares the two ways Codex is captured. A working hook
// fires in every session, so sessions that started without any hook event mean
// the hooks are not running, whatever Codex's configuration says.
type CodexHookActivity struct {
	HookSeen bool
	// SessionsStarted counts sessions that began, by the session files, after
	// startedAfter and at least settle ago. It is incomplete when HookSeen is
	// true.
	SessionsStarted int
}

// CodexHooksOnce looks for Codex hook events, named by hookNames, since a time.
// It reads the day files itself, newest first, and stops at the first hook
// event, so a healthy setup costs little.
func CodexHooksOnce(ctx context.Context, spoolDir string, hookNames []string, since, startedAfter, now time.Time, settle time.Duration) (CodexHookActivity, error) {
	// Names are kept in every privacy mode; a payload's transport is not.
	const sessionStart, rollout = "session_meta", "durable-jsonl"
	var filter spool.Prefilter
	for _, group := range [][]string{{"codex"}, append([]string{sessionStart}, hookNames...)} {
		if needles, ok := spool.IdentityNeedles(group); ok {
			filter = append(filter, needles)
		}
	}
	scanCtx, stop := context.WithCancel(ctx)
	defer stop()
	var found CodexHookActivity
	started := map[string]bool{}
	first := since.UTC().Truncate(24 * time.Hour)
	for day := now.UTC().Truncate(24 * time.Hour); !day.Before(first); day = day.AddDate(0, 0, -1) {
		err := spool.ScanDay(scanCtx, spoolDir, day.Format(time.DateOnly), filter, func() {}, func(ev event.Event) {
			switch {
			case ev.Source != "codex" || ev.Time.Before(since):
			case ev.Transport == rollout:
				if ev.Name == sessionStart && ev.SessionID != "" && ev.Time.After(startedAfter) && ev.Time.Before(now.Add(-settle)) {
					started[ev.SessionID] = true
				}
			case slices.Contains(hookNames, ev.Name):
				found.HookSeen = true
				stop()
			}
		})
		if found.HookSeen {
			break
		}
		if err != nil {
			return CodexHookActivity{}, err
		}
	}
	found.SessionsStarted = len(started)
	return found, nil
}
