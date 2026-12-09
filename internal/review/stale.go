package review

import (
	"context"
	"log/slog"
	"time"

	"dramadar-backend/internal/db/sqlc"
)

// DraftPatience is how long a crawled draft waits for an editor. A draft that
// was crawled longer ago and that no editor touched since (no edit, no news
// link, no state change) is rejected by the system; RejectedRetention later
// it is deleted like any rejected post.
const DraftPatience = 24 * time.Hour

// RejectStale rejects the crawled drafts left alone for DraftPatience before
// now, and records it in their history as an action without an editor. Drafts
// an editor typed in are never rejected this way. It returns how many.
func (s *Service) RejectStale(ctx context.Context, now time.Time) (int64, error) {
	return sqlc.New(s.pool).RejectStaleDrafts(ctx, sqlc.RejectStaleDraftsParams{Now: now, Before: now.Add(-DraftPatience)})
}

// ExpiringWithin is how soon before its automatic rejection a draft is
// called out (dashboard, notifications).
const ExpiringWithin = 4 * time.Hour

// ExpiringDrafts counts, by label, the crawled drafts the system will reject
// within ExpiringWithin of now. Every label is present, 0 when none.
func (s *Service) ExpiringDrafts(ctx context.Context, now time.Time) (map[string]int, error) {
	rows, err := sqlc.New(s.pool).CountExpiringDrafts(ctx, now.Add(ExpiringWithin-DraftPatience))
	if err != nil {
		return nil, err
	}
	out := map[string]int{"relevant": 0, "irrelevant": 0, "unknown": 0}
	for _, r := range rows {
		out[r.Relevance] = int(r.Posts)
	}
	return out, nil
}

// RejectStaleLoop runs RejectStale on start and then every interval until ctx is done.
func RejectStaleLoop(ctx context.Context, svc *Service, every time.Duration, logger *slog.Logger) {
	reject := func() {
		n, err := svc.RejectStale(ctx, time.Now())
		switch {
		case err != nil && ctx.Err() == nil:
			logger.ErrorContext(ctx, "reject stale drafts", "err", err)
		case n > 0:
			logger.InfoContext(ctx, "stale drafts rejected", "posts", n)
		}
	}
	reject()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			reject()
		}
	}
}
