package review

import (
	"context"
	"testing"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/dbtest"
)

// A post that came from a suggestion settles its request: once an editor has
// published or rejected the draft there is nothing left to decide, so the
// request leaves the Open tab by itself (decided 2026-12-11).
func TestDecidingADraftClosesTheRequestItCameFrom(t *testing.T) {
	for _, tc := range []struct {
		name, to, wantStatus string
	}{
		{"published", StatePublished, "done"},
		{"rejected", StateRejected, "dismissed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := dbtest.New(t)
			ctx := context.Background()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO editors (email, name, password_hash) VALUES ('e@example.com', 'BTV', 'x')`)
			var editor auth.Editor
			if err := pool.QueryRow(ctx, `SELECT id FROM editors`).Scan(&editor.ID); err != nil {
				t.Fatal(err)
			}
			// The channel Threads posts belong to is created by migration 00027.
			exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content,
			                         content_hash, verify_status, ai_summary, search_folded)
			      VALUES ('th-A', 'threads', 'A', 'https://www.threads.com/@a/post/A', 'draft', now(), 't', 'c',
			              'h', 'unverified', '', 't')`)
			// The suggestion this draft was read from, and one about another post.
			exec(`INSERT INTO post_requests (url, post_id) VALUES ('https://www.threads.com/@a/post/A', 'th-A')`)
			exec(`INSERT INTO post_requests (url) VALUES ('https://www.threads.com/@b/post/B')`)

			if _, err := NewService(pool).SetState(ctx, editor, "th-A", tc.to, Removal{Reason: "khac", Note: "n"}); err != nil {
				t.Fatal(err)
			}

			var status string
			var handledBy *int64
			if err := pool.QueryRow(ctx,
				`SELECT status, handled_by FROM post_requests WHERE post_id = 'th-A'`).Scan(&status, &handledBy); err != nil {
				t.Fatal(err)
			}
			if status != tc.wantStatus {
				t.Errorf("request status = %q, want %q", status, tc.wantStatus)
			}
			if handledBy == nil || *handledBy != editor.ID {
				t.Errorf("handled by %v, want the editor who decided the draft", handledBy)
			}
			// A request about another post is untouched.
			var other string
			if err := pool.QueryRow(ctx,
				`SELECT status FROM post_requests WHERE post_id IS NULL`).Scan(&other); err != nil {
				t.Fatal(err)
			}
			if other != "open" {
				t.Errorf("an unrelated request became %q", other)
			}
		})
	}
}
