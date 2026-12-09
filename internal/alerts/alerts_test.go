package alerts

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/review"
)

type messages struct{ texts []string }

func (m *messages) Send(_ context.Context, text string) error {
	m.texts = append(m.texts, text)
	return nil
}

func TestCheck(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('a', 'Nhóm A', 'https://example.com/a'), ('b', 'Nhóm B', 'https://example.com/b')`)
	run := func(group, status string) {
		t.Helper()
		exec(`INSERT INTO automation_runs (kind, status, group_id, finished_at) VALUES ('crawl', $1, $2, now())`, status, group)
	}
	// A: three failures after a success. B: two failures only.
	run("a", "failed")
	run("a", "succeeded")
	run("a", "failed")
	run("a", "failed")
	run("a", "failed")
	run("b", "failed")
	run("b", "failed")
	// A relevant crawled draft that will be rejected within the hour; an unknown one too (not announced)
	for _, p := range []struct{ id, relevance string }{{"r", "relevant"}, {"u", "unknown"}} {
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, origin, relevance, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, first_crawled_at)
		      VALUES ($1, 'a', $1, 'https://example.com/p', 'draft', 'ai', $2, $3, 't', 'c', 'h', 'unverified', '', 't', $3)`,
			p.id, p.relevance, now.Add(-23*time.Hour))
	}

	told := &messages{}
	w := NewWatcher(pool, review.NewService(pool), notify.NewService(pool, notify.Static(notify.Config{Enabled: true, Token: "t", ChatID: "c", SiteURL: ""}), slog.New(slog.NewTextHandler(io.Discard, nil))).WithSender(told))
	if err := w.Check(ctx, now); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(told.texts, "\n")
	if len(told.texts) != 2 || !strings.Contains(all, "Channel “Nhóm A” failed to crawl 3 times in a row") || strings.Contains(all, "Nhóm B") ||
		!strings.Contains(all, "1 Relevant post(s) nobody handled") {
		t.Errorf("messages = %q", told.texts)
	}

	// The same situation is not announced again; a fourth failure in the same run is not a new event
	run("a", "failed")
	if err := w.Check(ctx, now.Add(time.Minute)); err != nil || len(told.texts) != 2 {
		t.Errorf("second check: %q, %v", told.texts, err)
	}
	// Expiring drafts are announced again after ExpiringEvery
	if err := w.Check(ctx, now.Add(ExpiringEvery)); err != nil || len(told.texts) != 3 {
		t.Errorf("after %v: %q, %v", ExpiringEvery, told.texts, err)
	}
}
