package review

import (
	"context"
	"log/slog"
	"time"

	"dramadar-backend/internal/db/sqlc"
)

// RejectedRetention is how long a rejected or revoked (removed) post is kept
// before it is deleted. Until then an editor can still look at it in the
// "Rejected" or "Revoked" tab, and put it back.
const RejectedRetention = 48 * time.Hour

// PurgeRejected deletes, with their media and news links, the posts that were
// rejected or revoked more than RejectedRetention before now. It returns how many.
func (s *Service) PurgeRejected(ctx context.Context, now time.Time) (int64, error) {
	before := now.Add(-RejectedRetention)
	return sqlc.New(s.pool).PurgeRejectedPosts(ctx, &before)
}

// PurgeRejectedLoop purges on start and then every interval until ctx is done.
func PurgeRejectedLoop(ctx context.Context, svc *Service, every time.Duration, logger *slog.Logger) {
	purge := func() {
		n, err := svc.PurgeRejected(ctx, time.Now())
		switch {
		case err != nil && ctx.Err() == nil:
			logger.ErrorContext(ctx, "purge rejected and revoked posts", "err", err)
		case n > 0:
			logger.InfoContext(ctx, "purged rejected and revoked posts", "rows", n)
		}
	}
	purge()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			purge()
		}
	}
}
