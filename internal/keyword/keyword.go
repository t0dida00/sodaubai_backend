// Package keyword keeps the keywords taken from the published posts (the first
// kind of each post's subject, table post_keywords: the home page's "Đang hot") and counts the clicks on the ones
// the home page suggests (keyword_clicks: keyword and day only, no IP, cookie
// or user id).
package keyword

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
)

// Refresh rebuilds post_keywords from the published posts. Run it inside the
// transaction that changes a published post (q over that transaction), so the
// keywords never disagree with the posts.
func Refresh(ctx context.Context, q *sqlc.Queries) error {
	if err := q.ClearPostKeywords(ctx); err != nil {
		return err
	}
	return q.FillPostKeywords(ctx)
}

// Count is a keyword with its clicks.
type Count struct {
	Keyword string `json:"keyword"`
	Clicks  int    `json:"clicks"`
}

// Service records and reads the clicks.
type Service struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool, now func() time.Time) *Service {
	return &Service{pool: pool, now: now}
}

// RefreshAll rebuilds post_keywords on its own (at start).
func (s *Service) RefreshAll(ctx context.Context) error {
	return Refresh(ctx, sqlc.New(s.pool))
}

// Click counts one click on keyword for today; false when it is not a keyword
// of the published posts (nothing is counted then).
func (s *Service) Click(ctx context.Context, keyword string) (bool, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" || len(keyword) > 300 {
		return false, nil
	}
	n, err := sqlc.New(s.pool).RecordKeywordClick(ctx, sqlc.RecordKeywordClickParams{At: s.now(), Clicked: keyword})
	return n > 0, err
}

func day(t time.Time) pgtype.Date {
	y, m, d := post.InVietnam(t).Date()
	return pgtype.Date{Time: time.Date(y, m, d, 0, 0, 0, 0, time.UTC), Valid: true}
}

// Top returns the most clicked keywords of the last days (today included).
func (s *Service) Top(ctx context.Context, days, limit int) ([]Count, error) {
	rows, err := sqlc.New(s.pool).TopKeywordClicks(ctx, sqlc.TopKeywordClicksParams{
		Since: day(s.now().AddDate(0, 0, -(days - 1))), MaxItems: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Count, len(rows))
	for i, r := range rows {
		out[i] = Count{Keyword: r.Keyword, Clicks: int(r.Clicks)}
	}
	return out, nil
}

// Purge deletes the clicks of the days before now - keep.
func (s *Service) Purge(ctx context.Context, keep time.Duration) (int64, error) {
	return sqlc.New(s.pool).PurgeKeywordClicks(ctx, day(s.now().Add(-keep)))
}

// Register mounts the public POST /keyword-clicks {keyword} → 204. The home
// page sends it when a suggested keyword is clicked; failures are logged,
// never shown, and an unknown keyword is ignored.
func Register(r *httpx.Router, svc *Service, logger *slog.Logger) {
	r.Handle(http.MethodPost, "/keyword-clicks", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Keyword string `json:"keyword"`
		}
		if !httpx.DecodeJSON(w, req, &body) {
			return
		}
		if _, err := svc.Click(req.Context(), body.Keyword); err != nil {
			logger.ErrorContext(req.Context(), "record keyword click", "err", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// PurgeLoop deletes old clicks on start and then every interval until ctx is
// done; retention is read each time (the search log's setting).
func PurgeLoop(ctx context.Context, svc *Service, retention func(context.Context) (time.Duration, error), every time.Duration, logger *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		keep, err := retention(ctx)
		if err == nil {
			var n int64
			if n, err = svc.Purge(ctx, keep); err == nil && n > 0 {
				logger.InfoContext(ctx, "purged old keyword clicks", "rows", n)
			}
		}
		if err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "purge keyword clicks", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
