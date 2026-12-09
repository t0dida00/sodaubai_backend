package review

import (
	"context"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
)

func TestPurgeRejected(t *testing.T) {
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
	post := func(id, state string, reviewedAt *time.Time, updatedAt time.Time) {
		t.Helper()
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, reviewed_at, updated_at)
		      VALUES ($1, 'g', $1, 'https://example.com/p', $2::post_state, $3, 't', 'c', 'h', 'unverified', '', 't', $4, $3)`,
			id, state, updatedAt, reviewedAt)
		exec(`INSERT INTO media (post_id, id, position, type, src, width, height) VALUES ($1, 'img1', 0, 'image', 'https://example.com/i.jpg', 10, 10)`, id)
		exec(`INSERT INTO verified_links (post_id, position, title, publisher, url, published_at) VALUES ($1, 0, 't', 'p', 'https://example.com/n', now())`, id)
	}
	old, recent := ago(49), ago(47)
	post("rejected-old", "rejected", &old, ago(49))
	post("rejected-recent", "rejected", &recent, ago(47))
	// Rejected long ago but edited since: the rejection time counts, not the last edit.
	post("rejected-old-edited", "rejected", &old, ago(1))
	// Rejected without a recorded review (seeded data): the last change counts.
	post("rejected-old-unreviewed", "rejected", nil, ago(72))
	post("draft-old", "draft", nil, ago(500))
	post("published-old", "published", &old, ago(49))
	// Revoked posts go after the same 48 hours
	post("removed-old", "removed", &old, ago(49))
	post("removed-recent", "removed", &recent, ago(47))

	n, err := NewService(pool).PurgeRejected(ctx, now)
	if err != nil || n != 4 {
		t.Fatalf("purged %d posts, %v; want 4", n, err)
	}
	var left string
	if err := pool.QueryRow(ctx, `SELECT string_agg(id, ',' ORDER BY id) FROM posts`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != "draft-old,published-old,rejected-recent,removed-recent" {
		t.Errorf("posts left = %s", left)
	}
	// Media and news links of the deleted posts are gone; the others keep theirs.
	var media, links int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM media), (SELECT count(*) FROM verified_links)`).Scan(&media, &links); err != nil {
		t.Fatal(err)
	}
	if media != 4 || links != 4 {
		t.Errorf("media = %d, links = %d; want 4 and 4", media, links)
	}

	if n, err := NewService(pool).PurgeRejected(ctx, now); err != nil || n != 0 {
		t.Errorf("second purge = %d, %v; want nothing left to delete", n, err)
	}
}
