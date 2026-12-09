package postview

import (
	"context"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
)

func TestViewsAndHotKeywords(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	post := func(id, state, subject, location string) {
		t.Helper()
		var name, kind any
		if subject != "" {
			name, kind = subject, "Shop"
		}
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, subject_name, subject_kind, location)
		      VALUES ($1, 'g', $1, 'https://x', $2::post_state, $3, 's', 'c', $1, 'unverified', '', 't', $4, $5, $6)`,
			id, state, now, name, kind, location)
	}
	post("a", "published", "Lê Thị Nhi, Spa K", "Sài Gòn") // several names: the first one counts
	post("b", "published", "", "Sài Gòn")                  // no subject: no keyword (places are not keywords)
	post("c", "published", "Spa K", "Hà Nội")
	post("d", "draft", "Spa K", "Sài Gòn")

	svc := NewService(pool, func() time.Time { return now })
	view := func(client, id string, want bool) {
		t.Helper()
		if ok, err := svc.Record(ctx, client, id); err != nil || ok != want {
			t.Errorf("view of %s by %q = %v, %v; want %v", id, client, ok, err, want)
		}
	}
	view("1.1.1.1", "a", true)
	view("1.1.1.1", "a", false) // a reload
	view("2.2.2.2", "a", true)
	view("1.1.1.1", "b", true)
	view("1.1.1.1", "c", true)
	view("1.1.1.1", "d", false) // a draft is not public
	view("1.1.1.1", "nope", false)
	view("", "c", true) // the frontend without a token: every view counts
	view("", "c", true)

	now = now.Add(RepeatWindow) // the same visitor later on counts again
	view("1.1.1.1", "a", true)

	top, err := svc.Top(ctx, now.Add(-7*24*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, k := range top {
		got[k.Keyword] = k.Views
	}
	// Lê Thị Nhi: a (3); Spa K: c (3) only, not a's second name; no place
	if len(top) != 2 || got["Lê Thị Nhi"] != 3 || got["Spa K"] != 3 {
		t.Errorf("hot keywords = %+v", top)
	}

	// Old days are purged
	if n, err := svc.Purge(ctx, -24*time.Hour); err != nil || n != 3 {
		t.Errorf("purge = %d, %v; want the 3 rows of today", n, err)
	}
}
