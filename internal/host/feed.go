package host

import (
	"context"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/config"
	"agentfirehose/internal/event"
	"agentfirehose/internal/livesubscription"
	"agentfirehose/internal/tui"
)

// Feed is the daemonless view's Live Subscription.
type Feed struct {
	Events   <-chan event.Event
	History  []event.Event
	Sessions []livesubscription.Session
	// Worktrees lists the engine's spool-derived worktree lifetimes.
	Worktrees tui.WorktreeSource
}

// OpenLocalFeed composes the same production Capture Engine used by the
// daemon, preloads its durable Projections, and starts its Sources.
func OpenLocalFeed(ctx context.Context, cfg config.Config, home string) (Feed, error) {
	engine, err := NewEngine(cfg, home)
	if err != nil {
		return Feed{}, err
	}
	feed, err := openEngineFeedWithOwnership(ctx, engine, 500, 10000, true)
	if err != nil {
		_ = engine.Close()
		return Feed{}, err
	}
	return feed, nil
}

// OpenFeedForEngine opens the daemonless Feed over an already-built engine.
func OpenFeedForEngine(ctx context.Context, engine *capture.Engine) (Feed, error) {
	return openEngineFeed(ctx, engine, 500, 10000)
}

func openEngineFeed(ctx context.Context, engine *capture.Engine, initialLimit, reconcileLimit int) (Feed, error) {
	return openEngineFeedWithOwnership(ctx, engine, initialLimit, reconcileLimit, false)
}

func openEngineFeedWithOwnership(ctx context.Context, engine *capture.Engine, initialLimit, reconcileLimit int, closeEngine bool) (Feed, error) {
	feedCtx, stopFeed := context.WithCancel(ctx)
	sub, err := livesubscription.Open(feedCtx, engineSource{engine}, initialLimit, reconcileLimit)
	if err != nil {
		stopFeed()
		return Feed{}, err
	}
	go func() {
		_ = engine.Run(ctx)
		stopFeed()
		if closeEngine {
			_ = engine.Close()
		}
	}()
	return Feed{Events: sub.Events, History: sub.History, Sessions: sub.Sessions,
		Worktrees: EngineWorktrees(engine)}, nil
}

type engineSource struct{ engine *capture.Engine }

func (s engineSource) Recent(_ context.Context, limit int) ([]event.Event, error) {
	return s.engine.Recent(limit)
}

func (s engineSource) Subscribe(ctx context.Context) (<-chan event.Event, error) {
	return s.engine.Subscribe(ctx).Events, nil
}

func (s engineSource) Sessions(context.Context) ([]livesubscription.Session, error) {
	projected := s.engine.Sessions()
	sessions := make([]livesubscription.Session, len(projected))
	for i, session := range projected {
		sessions[i] = livesubscription.Session{
			ID: session.ID, Source: session.Source, Agent: session.Agent,
			Repo: session.Repo, CWD: session.CWD, State: string(session.State),
			StateSince: session.StateSince, StateReason: session.StateReason,
			LastTime: session.LastTime, HasError: session.HasError,
		}
	}
	return sessions, nil
}
