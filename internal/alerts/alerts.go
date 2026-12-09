// Package alerts watches for what needs an editor and tells them through
// package notify: channels that keep failing to crawl, and relevant drafts the
// system is about to reject because nobody handled them. (A stopped crawler
// account is announced by the crawler itself, at once.)
package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/review"
)

const (
	// Every is how often the checks run.
	Every = 5 * time.Minute
	// FailuresInARow is how many failed crawls of a channel in a row are announced.
	FailuresInARow = 3
	// ExpiringEvery is the least time between two messages about expiring drafts.
	ExpiringEvery = 2 * time.Hour
	// Keep is how long a sent notification is remembered.
	Keep = 30 * 24 * time.Hour
)

// Watcher runs the checks.
type Watcher struct {
	pool   *pgxpool.Pool
	review *review.Service
	notify *notify.Service
}

// NewWatcher creates a Watcher.
func NewWatcher(pool *pgxpool.Pool, reviewSvc *review.Service, n *notify.Service) *Watcher {
	return &Watcher{pool: pool, review: reviewSvc, notify: n}
}

// Check runs every check once.
func (w *Watcher) Check(ctx context.Context, now time.Time) error {
	q := sqlc.New(w.pool)
	failing, err := q.ListFailingChannels(ctx, FailuresInARow)
	if err != nil {
		return err
	}
	for _, c := range failing {
		w.notify.Once(ctx, fmt.Sprintf("crawl-failing:%s:%d", c.ID, c.StreakID), fmt.Sprintf("Channel “%s” failed to crawl %d times in a row. Check the channel and its bot account.", c.Name, c.Failures), "/admin/channels")
	}

	expiring, err := w.review.ExpiringDrafts(ctx, now)
	if err != nil {
		return err
	}
	if n := expiring["relevant"]; n > 0 {
		w.notify.Once(ctx, "expiring-relevant:"+now.Truncate(ExpiringEvery).UTC().Format(time.RFC3339),
			fmt.Sprintf("%d Relevant post(s) nobody handled will be rejected automatically in the next %d hours.", n, int(review.ExpiringWithin.Hours())),
			"/admin/posts")
	}
	return q.PurgeNotifications(ctx, now.Add(-Keep))
}

// Loop checks on start and then every interval until ctx is done; a failed
// check is logged and the next one is tried as usual.
func Loop(ctx context.Context, w *Watcher, every time.Duration, logger *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := w.Check(ctx, time.Now()); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "alerts", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
