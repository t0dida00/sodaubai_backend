// Package searchlog records the keywords searched on the public site, for the
// "most searched" list of the admin dashboard. Only the normalized keyword and
// the time are stored: no IP, cookie or user agent. Old rows are purged. A
// visitor repeating a keyword within RepeatWindow is counted once (the check
// is kept in memory only).
package searchlog

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
)

// Keywords shorter or longer than this are not recorded.
const (
	minRunes = 2
	maxRunes = 100
)

// NormalizeQuery trims, single-spaces, lowercases and NFC-normalizes a search,
// keeping diacritics ("Quán" and "quan" are different searches). ok is false
// for keywords that should not be recorded.
func NormalizeQuery(q string) (normalized string, ok bool) {
	// Code typed in the search box is searched for (shown escaped), but never kept in the log
	if httpx.HasCode(q) {
		return "", false
	}
	q = strings.ToLower(strings.Join(strings.Fields(norm.NFC.String(q)), " "))
	n := utf8.RuneCountInString(q)
	return q, n >= minRunes && n <= maxRunes
}

// Count is a keyword and how many times it was searched.
type Count struct {
	Query string `json:"query"`
	Count int    `json:"count"`
}

// Service records and aggregates searches.
type Service struct {
	q       *sqlc.Queries
	now     func() time.Time
	repeats *repeats
}

// NewService creates a Service.
func NewService(conn sqlc.DBTX, now func() time.Time) *Service {
	return &Service{q: sqlc.New(conn), now: now, repeats: newRepeats(now)}
}

// Record stores one search by client (the visitor's address, "" when
// unknown); keywords that should not be recorded, and a keyword the same
// client searched within RepeatWindow, are ignored.
func (s *Service) Record(ctx context.Context, client, query string) error {
	q, ok := NormalizeQuery(query)
	if !ok || !s.repeats.first(client, q) {
		return nil
	}
	return s.q.InsertSearchQuery(ctx, q)
}

// Top returns the most searched keywords since a time.
func (s *Service) Top(ctx context.Context, since time.Time, limit int) ([]Count, error) {
	rows, err := s.q.TopSearchQueries(ctx, sqlc.TopSearchQueriesParams{Since: since, MaxItems: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]Count, len(rows))
	for i, r := range rows {
		out[i] = Count{Query: r.Query, Count: int(r.Count)}
	}
	return out, nil
}

// Purge deletes searches older than retention.
func (s *Service) Purge(ctx context.Context, retention time.Duration) (int64, error) {
	return s.q.PurgeSearchQueries(ctx, s.now().Add(-retention))
}

// PurgeLoop purges on start and then every interval until ctx is done;
// retention is read each time so a changed setting applies without a restart.
func PurgeLoop(ctx context.Context, svc *Service, retention func(context.Context) (time.Duration, error), every time.Duration, logger *slog.Logger) {
	purge := func() {
		keep, err := retention(ctx)
		if err == nil {
			var n int64
			if n, err = svc.Purge(ctx, keep); err == nil && n > 0 {
				logger.InfoContext(ctx, "purged old search keywords", "rows", n)
			}
		}
		if err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "purge search keywords", "err", err)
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

// Register mounts the public POST /search-log {q} → 204. The frontend calls it
// once the visitor has stopped typing; failures are logged, never shown.
func Register(r *httpx.Router, svc *Service, logger *slog.Logger) {
	r.Handle(http.MethodPost, "/search-log", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Q string `json:"q"`
		}
		if !httpx.DecodeJSON(w, req, &body) {
			return
		}
		if err := svc.Record(req.Context(), httpx.ClientIP(req), body.Q); err != nil {
			logger.ErrorContext(req.Context(), "record search", "err", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
