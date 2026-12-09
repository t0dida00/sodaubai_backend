// Package postview counts the views of the public post pages, per post and
// day (table post_views: post and day only, no IP, cookie or user id), and
// ranks the subjects of the posts read the most (the first name of a subject
// naming several): the admin dashboard's hot keywords. A visitor reading the same post again within
// RepeatWindow is counted once (the check keeps the address in memory only).
package postview

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
)

// RepeatWindow: the same visitor reading the same post again within this time
// is not counted again (a reload, going back and forth).
const RepeatWindow = 30 * time.Minute

// maxRemembered bounds the memory of the repeat check; past it, every entry is
// forgotten (a repeat may then be counted once more).
const maxRemembered = 200_000

// Keyword is a subject with the views of the posts about it.
type Keyword struct {
	Keyword string `json:"keyword"`
	Views   int    `json:"views"`
}

// Service records views and ranks keywords.
type Service struct {
	pool *pgxpool.Pool
	now  func() time.Time

	mu    sync.Mutex
	seen  map[string]time.Time
	swept time.Time
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool, now func() time.Time) *Service {
	return &Service{pool: pool, now: now, seen: map[string]time.Time{}, swept: now()}
}

// Record counts one view of a published post by client (the visitor's
// address; "" when unknown: the frontend speaking for every visitor, whose
// views all count). It reports whether the view was counted: false for a post
// that is not published, or a repeat within RepeatWindow.
func (s *Service) Record(ctx context.Context, client, postID string) (bool, error) {
	if postID == "" || len(postID) > 200 || !s.first(client, postID) {
		return false, nil
	}
	n, err := sqlc.New(s.pool).RecordPostView(ctx, sqlc.RecordPostViewParams{At: s.now(), PostID: postID})
	return n > 0, err
}

// first reports whether client has not viewed postID within RepeatWindow, and remembers this view.
func (s *Service) first(client, postID string) bool {
	if client == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if now.Sub(s.swept) >= RepeatWindow || len(s.seen) >= maxRemembered {
		s.swept = now
		for k, at := range s.seen {
			if now.Sub(at) >= RepeatWindow {
				delete(s.seen, k)
			}
		}
		if len(s.seen) >= maxRemembered {
			clear(s.seen)
		}
	}
	key := client + "\x00" + postID
	if at, ok := s.seen[key]; ok && now.Sub(at) < RepeatWindow {
		return false
	}
	s.seen[key] = now
	return true
}

// Top returns the subjects (first name only) of the posts viewed the most
// since a time (from that day on, Vietnam time), most viewed first.
func (s *Service) Top(ctx context.Context, since time.Time, limit int) ([]Keyword, error) {
	rows, err := sqlc.New(s.pool).HotKeywordsByViews(ctx, sqlc.HotKeywordsByViewsParams{Since: day(since), MaxItems: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]Keyword, len(rows))
	for i, r := range rows {
		out[i] = Keyword{Keyword: r.Keyword, Views: int(r.Views)}
	}
	return out, nil
}

// Purge deletes the views of the days before retention.
func (s *Service) Purge(ctx context.Context, retention time.Duration) (int64, error) {
	return sqlc.New(s.pool).PurgePostViews(ctx, day(s.now().Add(-retention)))
}

// day is t's calendar day in Vietnam time.
func day(t time.Time) pgtype.Date {
	y, m, d := post.InVietnam(t).Date()
	return pgtype.Date{Time: time.Date(y, m, d, 0, 0, 0, 0, time.UTC), Valid: true}
}

// Register mounts the public POST /posts/{id}/view → 204. The frontend's post
// page calls it once it is shown; failures are logged, never shown.
func Register(r *httpx.Router, svc *Service, logger *slog.Logger) {
	r.Handle(http.MethodPost, "/posts/{id}/view", func(w http.ResponseWriter, req *http.Request) {
		if _, err := svc.Record(req.Context(), httpx.ClientIP(req), req.PathValue("id")); err != nil {
			logger.ErrorContext(req.Context(), "record post view", "err", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// PurgeLoop deletes old views on start and then every interval until ctx is
// done; retention is read each time (the search log's setting).
func PurgeLoop(ctx context.Context, svc *Service, retention func(context.Context) (time.Duration, error), every time.Duration, logger *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		keep, err := retention(ctx)
		if err == nil {
			var n int64
			if n, err = svc.Purge(ctx, keep); err == nil && n > 0 {
				logger.InfoContext(ctx, "purged old post views", "rows", n)
			}
		}
		if err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "purge post views", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
