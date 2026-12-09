package keyword

import (
	"context"
	"slices"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/db/sqlc"
)

func TestKeywordsAndClicks(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	post := func(id, state, subject, location string, at time.Time) {
		t.Helper()
		var subj *string
		if subject != "" {
			subj = &subject
		}
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, subject_name, location, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, subject_kind)
		      VALUES ($1, 'g', $1, 'https://example.com/p', $2::post_state, $3, $4, $5, 't', 'c', 'h', 'unverified', '', 't',
		              CASE WHEN $4::text IS NULL THEN NULL ELSE 'Shop' END)`,
			id, state, at, subj, location)
	}
	post("a", "published", "Shop A", "Quận 3", now.Add(-3*time.Hour))
	post("b", "published", "", "Quận 3", now.Add(-2*time.Hour))
	post("c", "published", "Quận 3", "Quận 3", now.Add(-time.Hour)) // both: counted once, a subject
	post("d", "draft", "Shop nháp", "Hà Nội", now)                  // not public

	q := sqlc.New(pool)
	if err := Refresh(ctx, q); err != nil {
		t.Fatal(err)
	}
	got, err := q.ListPostKeywords(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Quận 3", "Shop A"}; !slices.Equal(got, want) {
		t.Errorf("keywords = %v, want %v", got, want)
	}
	var posts int
	var kind string
	if err := pool.QueryRow(ctx, `SELECT posts, kind FROM post_keywords WHERE keyword = 'Quận 3'`).Scan(&posts, &kind); err != nil || posts != 3 || kind != "subject" {
		t.Errorf("Quận 3: %d posts, %s, %v", posts, kind, err)
	}

	svc := NewService(pool, func() time.Time { return now })
	for range 3 {
		if ok, err := svc.Click(ctx, " Quận 3 "); !ok || err != nil {
			t.Fatalf("click = %v, %v", ok, err)
		}
	}
	if ok, _ := svc.Click(ctx, "Shop A"); !ok {
		t.Error("click on Shop A not counted")
	}
	// Not a keyword of the published posts: ignored
	if ok, _ := svc.Click(ctx, "Shop nháp"); ok {
		t.Error("a draft's keyword was counted")
	}
	top, err := svc.Top(ctx, 7, 10)
	if err != nil || len(top) != 2 || top[0] != (Count{"Quận 3", 3}) || top[1] != (Count{"Shop A", 1}) {
		t.Errorf("top = %+v, %v", top, err)
	}
	// One row per keyword and day
	var rows int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM keyword_clicks`).Scan(&rows)
	if rows != 2 {
		t.Errorf("click rows = %d, want 2", rows)
	}
	// Purged after the retention
	later := NewService(pool, func() time.Time { return now.AddDate(0, 0, 91) })
	if n, err := later.Purge(ctx, 90*24*time.Hour); err != nil || n != 2 {
		t.Errorf("purge = %d, %v", n, err)
	}
}
