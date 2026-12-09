package crawlreport

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/crawler"
	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/notify"
)

// sent records the messages instead of sending them.
type sent struct {
	mu   sync.Mutex
	msgs []string
}

func (s *sent) Send(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, text)
	return nil
}

func (s *sent) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.msgs...)
}

func setup(t *testing.T) (*pgxpool.Pool, *Reporter, *sent) {
	t.Helper()
	pool := dbtest.New(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Hóng biến', 'https://www.facebook.com/groups/g')`); err != nil {
		t.Fatal(err)
	}
	out := &sent{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := notify.NewService(pool, notify.Static(notify.Config{Enabled: true, Token: "t", ChatID: "c", SiteURL: "https://site.example/"}), logger).WithSender(out)
	r := New(ctx, pool, n, logger)
	r.Poll = 10 * time.Millisecond
	return pool, r, out
}

func addPost(t *testing.T, pool *pgxpool.Pool, id, title, relevance string, checked bool) {
	t.Helper()
	var at any
	if checked {
		at = time.Now()
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
	                         verify_status, ai_summary, search_folded, relevance, relevance_checked_at)
	      VALUES ($1, 'g', $1, 'https://x/'||$1, 'draft', now(), $2, 'c', 'h', 'unverified', '', 't', $3, $4)`, id, title, relevance, at); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, out *sent, n int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if msgs := out.all(); len(msgs) >= n {
			return msgs
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %d messages, want %d", len(out.all()), n)
	return nil
}

func TestTextCountsByLabelAndListsTheRelevantPosts(t *testing.T) {
	posts := []sqlc.ListReportedPostsRow{
		{ID: "fb-1", Summary: "Shop  lừa\ncọc <b>&", Url: "https://www.facebook.com/groups/g/posts/1/", Relevance: "relevant"},
		{ID: "fb-2", Summary: "Bán xe", Relevance: "irrelevant"},
		{ID: "fb-3", Summary: "?", Relevance: "unknown"},
		{ID: "fb-4", Summary: strings.Repeat("a", 200), Url: "https://www.facebook.com/groups/g/posts/4/?a=1&b=2", Relevance: "relevant"},
	}
	text := Text(crawler.Report{Channel: "Hóng biến", Bot: "FB Bot"}, posts)
	// No bot name; each relevant title is a link to the original post, escaped for Telegram's HTML
	want := "✅ Crawled “Hóng biến”: 2/1/1/4\n• <a href=\"https://www.facebook.com/groups/g/posts/1/\">Shop lừa cọc &lt;b&gt;&amp;</a>\n• <a href=\"https://www.facebook.com/groups/g/posts/4/?a=1&amp;b=2\">" +
		strings.Repeat("a", TitleRunes-1) + "…</a>"
	if text != want {
		t.Errorf("text =\n%s\nwant\n%s", text, want)
	}
	// Nothing relevant: only the counts
	if text := Text(crawler.Report{Channel: "C", Bot: "B"}, posts[1:3]); text != "✅ Crawled “C”: 0/1/1/2" {
		t.Errorf("text = %q", text)
	}
	// Every relevant post is listed, however many
	var many []sqlc.ListReportedPostsRow
	for range 60 {
		many = append(many, sqlc.ListReportedPostsRow{ID: "x", Summary: "t", Url: "https://www.facebook.com/x", Relevance: "relevant"})
	}
	if text := Text(crawler.Report{}, many); strings.Count(text, "• ") != 60 {
		t.Errorf("long list has %d lines", strings.Count(text, "• "))
	}
	// A title without a web address stays plain text
	noURL := []sqlc.ListReportedPostsRow{{Summary: "Không link", Url: "javascript:alert(1)", Relevance: "relevant"}}
	if text := Text(crawler.Report{Channel: "C"}, noURL); text != "✅ Crawled “C”: 1/0/0/1\n• Không link" {
		t.Errorf("no link = %q", text)
	}
}

func TestReportsWaitForTheClassifier(t *testing.T) {
	pool, r, out := setup(t)
	r.Classifying = func(context.Context) bool { return true }
	addPost(t, pool, "fb-1", "Shop lừa cọc", "unknown", false)
	addPost(t, pool, "fb-2", "Bán xe", "irrelevant", true)

	r.Crawled(crawler.Report{RunID: 7, Channel: "Hóng biến", Bot: "FB Bot", NewIDs: []string{"fb-1", "fb-2"}})
	time.Sleep(60 * time.Millisecond)
	if msgs := out.all(); len(msgs) != 0 {
		t.Fatalf("sent before the classifier was done: %v", msgs)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE posts SET relevance = 'relevant', relevance_checked_at = now() WHERE id = 'fb-1'`); err != nil {
		t.Fatal(err)
	}
	msgs := waitFor(t, out, 1)
	if !strings.Contains(msgs[0], "✅ Crawled “Hóng biến”: 1/1/0/2") || !strings.Contains(msgs[0], `• <a href="https://x/fb-1">Shop lừa cọc</a>`) {
		t.Errorf("report = %s", msgs[0])
	}
	// The same run is never told twice
	r.Crawled(crawler.Report{RunID: 7, Channel: "Hóng biến", Bot: "FB Bot", NewIDs: []string{"fb-1", "fb-2"}})
	time.Sleep(60 * time.Millisecond)
	if n := len(out.all()); n != 1 {
		t.Errorf("messages = %d, want 1", n)
	}
}

func TestReportsDoNotWaitForeverOrWhenNothingClassifies(t *testing.T) {
	pool, r, out := setup(t)
	addPost(t, pool, "fb-1", "Chưa phân loại", "unknown", false)
	// The classifier is off: sent at once, the post counted as unknown
	r.Crawled(crawler.Report{RunID: 1, Channel: "C", Bot: "B", NewIDs: []string{"fb-1"}})
	if msgs := waitFor(t, out, 1); !strings.Contains(msgs[0], "0/0/1/1") {
		t.Errorf("report = %s", msgs[0])
	}
	// The classifier is on but slow: sent after MaxWait anyway
	r.Classifying = func(context.Context) bool { return true }
	r.MaxWait = 50 * time.Millisecond
	r.Crawled(crawler.Report{RunID: 2, Channel: "C", Bot: "B", NewIDs: []string{"fb-1"}})
	waitFor(t, out, 2)
}

func TestFailuresAreToldAtOnceAndQuietCrawlsNotAtAll(t *testing.T) {
	_, r, out := setup(t)
	r.Crawled(crawler.Report{RunID: 3, Channel: "Không sợ chó", Bot: "FB Bot", Failure: "Could not crawl the channel"})
	msgs := out.all()
	if len(msgs) != 1 || msgs[0] != "❌ Crawl failed “Không sợ chó”: Could not crawl the channel\nhttps://site.example/admin/channels" {
		t.Fatalf("failure = %q", msgs)
	}
	// A stopped account is told by the crawler itself; a crawl with nothing new says nothing
	r.Crawled(crawler.Report{RunID: 4, Channel: "C", Bot: "B", Failure: "checkpoint", Stopped: true})
	r.Crawled(crawler.Report{RunID: 5, Channel: "C", Bot: "B"})
	time.Sleep(50 * time.Millisecond)
	if n := len(out.all()); n != 1 {
		t.Errorf("messages = %d, want 1", n)
	}
}

func TestALongReportGoesOutAsSeveralMessages(t *testing.T) {
	pool, r, out := setup(t)
	var ids []string
	for i := range 40 {
		id := fmt.Sprintf("fb-%d", i)
		addPost(t, pool, id, strings.Repeat("Tiêu đề dài ", 10), "relevant", true)
		ids = append(ids, id)
	}
	r.Crawled(crawler.Report{RunID: 9, Channel: "C", Bot: "B", NewIDs: ids})
	msgs := waitFor(t, out, 2)
	lines := 0
	for _, m := range msgs {
		if utf8.RuneCountInString(m) > notify.MaxMessage {
			t.Errorf("a message has %d characters", utf8.RuneCountInString(m))
		}
		lines += strings.Count(m, "• ")
	}
	if !strings.HasPrefix(msgs[0], "✅ Crawled “C”: 40/0/0/40") || lines != 40 {
		t.Errorf("%d messages listing %d posts", len(msgs), lines)
	}
}
