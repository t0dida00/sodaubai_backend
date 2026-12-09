package review

import (
	"context"
	"maps"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
)

func TestRejectStale(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }

	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	exec(`INSERT INTO editors (email, name, password_hash) VALUES ('e@example.com', 'Biên tập viên', 'x')`)
	post := func(id, state, origin string, crawledAt time.Time, reviewedAt *time.Time) {
		t.Helper()
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, origin, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, first_crawled_at, reviewed_at)
		      VALUES ($1, 'g', $1, 'https://example.com/p', $2::post_state, $3, $4, 't', 'c', 'h', 'unverified', '', 't', $4, $5)`,
			id, state, origin, crawledAt, reviewedAt)
	}
	audit := func(id string, at time.Time) {
		t.Helper()
		exec(`INSERT INTO audit_log (editor_id, action, post_id, details, created_at)
		      VALUES ((SELECT id FROM editors LIMIT 1), 'update', $1, '{"fields":["summary"]}', $2)`, id, at)
	}
	recent := ago(2)

	post("untouched-old", "draft", "ai", ago(25), nil)
	post("untouched-recent", "draft", "ai", ago(23), nil)
	// Crawled long ago, but an editor edited it an hour ago
	post("edited-recently", "draft", "ai", ago(40), nil)
	audit("edited-recently", ago(1))
	// Edited, but more than 24 hours ago: left alone since
	post("edited-long-ago", "draft", "ai", ago(60), nil)
	audit("edited-long-ago", ago(30))
	// Moved back from rejected to draft two hours ago
	post("back-to-draft", "draft", "ai", ago(60), &recent)
	// Typed in by an editor: never rejected by the system
	post("manual-old", "draft", "manual", ago(100), nil)
	// Other states are not touched
	post("published-old", "published", "ai", ago(100), nil)

	svc := NewService(pool)
	n, err := svc.RejectStale(ctx, now)
	if err != nil || n != 2 {
		t.Fatalf("rejected %d posts, %v; want 2", n, err)
	}
	var rejected string
	if err := pool.QueryRow(ctx, `SELECT string_agg(id, ',' ORDER BY id) FROM posts WHERE state = 'rejected' AND reviewed_at = $1 AND reviewed_by IS NULL`, now).Scan(&rejected); err != nil {
		t.Fatal(err)
	}
	if rejected != "edited-long-ago,untouched-old" {
		t.Errorf("rejected = %s", rejected)
	}

	// The history says the system did it: a state change without an editor
	p, err := svc.Get(ctx, "untouched-old")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.History) != 1 || p.History[0].Action != "state" || p.History[0].Editor != "" ||
		string(p.History[0].Details) != `{"to": "rejected", "auto": true, "from": "draft"}` {
		t.Errorf("history = %+v (%s)", p.History, p.History[0].Details)
	}

	// A second pass finds nothing; the purge deletes them 48 hours after the rejection, not before
	if n, err := svc.RejectStale(ctx, now); err != nil || n != 0 {
		t.Errorf("second pass rejected %d, %v", n, err)
	}
	if n, err := svc.PurgeRejected(ctx, now.Add(47*time.Hour)); err != nil || n != 0 {
		t.Errorf("purged %d after 47h, %v; want 0", n, err)
	}
	if n, err := svc.PurgeRejected(ctx, now.Add(49*time.Hour)); err != nil || n != 2 {
		t.Errorf("purged %d after 49h, %v; want 2", n, err)
	}
}

func TestExpiringDrafts(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Truncate(time.Second)
	ago := func(h float64) time.Time { return now.Add(-time.Duration(h * float64(time.Hour))) }
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	post := func(id, origin, relevance string, crawledAt time.Time) {
		t.Helper()
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, origin, relevance, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, first_crawled_at)
		      VALUES ($1, 'g', $1, 'https://example.com/p', 'draft', $2, $3, $4, 't', 'c', 'h', 'unverified', '', 't', $4)`,
			id, origin, relevance, crawledAt)
	}
	post("unknown-21h", "ai", "unknown", ago(21))       // rejected in 3 hours: called out
	post("irrelevant-23h", "ai", "irrelevant", ago(23)) // in 1 hour
	post("relevant-10h", "ai", "relevant", ago(10))     // in 14 hours: not yet
	post("manual-23h", "manual", "unknown", ago(23))    // never rejected by the system

	svc := NewService(pool)
	got, err := svc.ExpiringDrafts(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"relevant": 0, "irrelevant": 1, "unknown": 1}; !maps.Equal(got, want) {
		t.Errorf("expiring = %v, want %v", got, want)
	}

	// Each crawled draft carries when it will be rejected; a manual one does not
	list, err := svc.List(ctx, StateDraft, 1, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range list.Items {
		switch it.ID {
		case "manual-23h":
			if it.ExpiresAt != nil {
				t.Errorf("%s: expiresAt %v, want none", it.ID, it.ExpiresAt)
			}
		case "unknown-21h":
			if it.ExpiresAt == nil || !it.ExpiresAt.Equal(ago(21).Add(DraftPatience)) {
				t.Errorf("%s: expiresAt %v, want %v", it.ID, it.ExpiresAt, ago(21).Add(DraftPatience))
			}
		}
	}

	// An editor's action pushes the deadline back
	exec(`INSERT INTO editors (email, name, password_hash) VALUES ('e@example.com', 'E', 'x')`)
	exec(`INSERT INTO audit_log (editor_id, action, post_id, details) VALUES ((SELECT id FROM editors), 'update', 'unknown-21h', '{"fields":[]}')`)
	if got, _ := svc.ExpiringDrafts(ctx, now); got["unknown"] != 0 {
		t.Errorf("after an edit: %v, want no unknown post expiring", got)
	}
}
