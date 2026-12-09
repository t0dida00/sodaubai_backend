package review

import (
	"context"
	"slices"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
)

// Drafts are listed by when they were crawled, newest crawl first; the posts
// of one crawl (same crawl time) are listed newest post first.
func TestDraftsAreListedByCrawlTime(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return day.Add(time.Duration(h) * time.Hour) }

	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	draft := func(id string, postedAt, crawledAt time.Time) {
		t.Helper()
		exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                         verify_status, ai_summary, search_folded, first_crawled_at)
		      VALUES ($1, 'g', $1, 'https://example.com/p', 'draft', $2, 't', 'c', 'h', 'unverified', '', 't', $3)`,
			id, postedAt, crawledAt)
	}
	// First crawl (10:00): two posts. Second crawl (12:00): an older post the first crawl had not reached, and a new one.
	draft("first-crawl-newer", at(9), at(10))
	draft("first-crawl-older", at(8), at(10))
	draft("second-crawl-old-post", at(1), at(12))
	draft("second-crawl-new-post", at(11), at(12))

	list, err := NewService(pool).List(ctx, "draft", 1, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(list.Items))
	for i, it := range list.Items {
		ids[i] = it.ID
	}
	want := []string{"second-crawl-new-post", "second-crawl-old-post", "first-crawl-newer", "first-crawl-older"}
	if !slices.Equal(ids, want) {
		t.Errorf("draft order = %v, want %v", ids, want)
	}

	// A post nobody has judged is "unknown"; the classifier's verdict is listed.
	exec(`UPDATE posts SET relevance = 'relevant' WHERE id = 'first-crawl-older'`)
	if list, err = NewService(pool).List(ctx, "draft", 1, Filter{}); err != nil {
		t.Fatal(err)
	}
	if got := []string{list.Items[0].Relevance, list.Items[3].Relevance}; !slices.Equal(got, []string{"unknown", "relevant"}) {
		t.Errorf("relevance = %v, want [unknown relevant]", got)
	}

	// Filters: by label, by channel, by origin; the counts of every state follow the filter.
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('h', 'Nhóm khác', 'https://example.com/h')`)
	exec(`UPDATE posts SET group_id = 'h', origin = 'manual' WHERE id = 'second-crawl-old-post'`)
	exec(`UPDATE posts SET state = 'published' WHERE id = 'first-crawl-newer'`)
	for _, c := range []struct {
		name   string
		filter Filter
		want   []string
		drafts int
		live   int
	}{
		{"label", Filter{Relevance: "relevant"}, []string{"first-crawl-older"}, 1, 0},
		{"unjudged", Filter{Relevance: "unknown"}, []string{"second-crawl-new-post", "second-crawl-old-post"}, 2, 1},
		{"channel", Filter{GroupID: "h"}, []string{"second-crawl-old-post"}, 1, 0},
		{"origin", Filter{Origin: "ai"}, []string{"second-crawl-new-post", "first-crawl-older"}, 2, 1},
		{"all three", Filter{Relevance: "unknown", GroupID: "h", Origin: "manual"}, []string{"second-crawl-old-post"}, 1, 0},
		{"nothing matches", Filter{Relevance: "irrelevant"}, []string{}, 0, 0},
	} {
		list, err := NewService(pool).List(ctx, "draft", 1, c.filter)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		ids := make([]string, len(list.Items))
		for i, it := range list.Items {
			ids[i] = it.ID
		}
		if !slices.Equal(ids, c.want) || list.Total != c.drafts || list.Counts["draft"] != c.drafts || list.Counts["published"] != c.live {
			t.Errorf("%s: ids %v, total %d, counts %v; want %v, %d drafts, %d published", c.name, ids, list.Total, list.Counts, c.want, c.drafts, c.live)
		}
	}
	// Title search: words of the title, with or without diacritics; the location or channel do not count
	exec(`UPDATE posts SET search_folded = 'khach to quan pho ba sau | quan 3' WHERE id = 'first-crawl-older'`)
	exec(`UPDATE posts SET search_folded = 'va cham tren cau | quan pho moi' WHERE id = 'second-crawl-new-post'`)
	for _, c := range []struct {
		title string
		want  []string
	}{
		{"Quán Phở", []string{"first-crawl-older"}},
		{"  quan   pho  ", []string{"first-crawl-older"}},
		{"va chạm", []string{"second-crawl-new-post"}},
		{"quận 3", []string{}}, // the location, not the title
	} {
		list, err := NewService(pool).List(ctx, "draft", 1, Filter{Title: c.title})
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, it := range list.Items {
			ids = append(ids, it.ID)
		}
		if !slices.Equal(ids, c.want) || list.Counts["draft"] != len(c.want) {
			t.Errorf("title %q: ids %v, draft count %d; want %v", c.title, ids, list.Counts["draft"], c.want)
		}
	}

	if _, err := NewService(pool).List(ctx, "draft", 1, Filter{Relevance: "maybe"}); err != ErrInvalidFilter {
		t.Errorf("unknown label: %v, want ErrInvalidFilter", err)
	}
	if _, err := NewService(pool).List(ctx, "draft", 1, Filter{Origin: "robot"}); err != ErrInvalidFilter {
		t.Errorf("unknown origin: %v, want ErrInvalidFilter", err)
	}
}
