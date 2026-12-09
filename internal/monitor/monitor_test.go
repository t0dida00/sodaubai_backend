package monitor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/httpx"
)

func setup(t *testing.T) (*pgxpool.Pool, context.Context, func(string, ...any)) {
	t.Helper()
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	return pool, ctx, exec
}

func TestCrawls(t *testing.T) {
	pool, ctx, exec := setup(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	exec(`INSERT INTO bot_accounts (label, secret_ref, status) VALUES ('Bot 1', 'fb/bot-1', 'active')`)
	exec(`INSERT INTO tracked_groups (id, name, url, bot_account_id, last_crawled_at)
	      VALUES ('a', 'Nhóm A', 'https://www.facebook.com/groups/a', 1, $1),
	             ('b', 'Nhóm B', 'https://www.facebook.com/groups/b', NULL, NULL)`, now.Add(-2*time.Hour))
	run := func(status string, startedAgo time.Duration, found, items int, message any) {
		t.Helper()
		started := now.Add(-startedAgo)
		var finished any
		if status != "running" {
			finished = started.Add(42 * time.Second)
		}
		exec(`INSERT INTO automation_runs (kind, status, group_id, bot_account_id, found, items, message, started_at, finished_at)
		      VALUES ('crawl', $1, 'a', 1, $2, $3, $4, $5, $6)`, status, found, items, message, started, finished)
	}
	run("succeeded", 2*time.Hour, 12, 3, nil)
	run("failed", time.Hour, 0, 0, "Không quét được kênh")
	run("running", 30*time.Minute, 0, 0, nil) // cut short: the crawler stopped
	run("running", time.Minute, 0, 0, nil)
	exec(`INSERT INTO automation_runs (kind, status) VALUES ('analyze', 'succeeded')`) // not a crawl

	svc := NewService(pool, func() time.Time { return now })
	log, err := svc.Crawls(ctx, "", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if log.Total != 4 || len(log.Items) != 4 {
		t.Fatalf("total %d, items %d; want 4 crawls", log.Total, len(log.Items))
	}
	statuses := []string{}
	for _, c := range log.Items {
		statuses = append(statuses, c.Status)
	}
	if want := []string{"running", "interrupted", "failed", "succeeded"}; !equal(statuses, want) {
		t.Errorf("statuses newest first = %v, want %v", statuses, want)
	}
	done := log.Items[3]
	if done.Found != 12 || done.New != 3 || done.DurationSeconds == nil || *done.DurationSeconds != 42 ||
		done.Channel == nil || done.Channel.Name != "Nhóm A" || done.Bot == nil || done.Bot.Label != "Bot 1" {
		t.Errorf("succeeded crawl = %+v", done)
	}
	if log.Items[0].DurationSeconds != nil || log.Items[0].FinishedAt != nil {
		t.Error("a running crawl has no duration")
	}

	// Every Facebook channel, with its last attempt (or none).
	if len(log.Channels) != 2 {
		t.Fatalf("channels = %+v", log.Channels)
	}
	a, b := log.Channels[0], log.Channels[1]
	if a.ID != "a" || a.Bot == nil || a.BotStatus != "active" || a.LastCrawl == nil || a.LastCrawl.Status != "running" || a.LastCrawledAt == nil {
		t.Errorf("channel a = %+v", a)
	}
	if b.ID != "b" || b.Bot != nil || b.LastCrawl != nil || b.LastCrawledAt != nil {
		t.Errorf("channel b = %+v", b)
	}

	// Filters.
	if log, err := svc.Crawls(ctx, "interrupted", "", 1); err != nil || log.Total != 1 {
		t.Errorf("interrupted: %d, %v", log.Total, err)
	}
	if log, err := svc.Crawls(ctx, "", "b", 1); err != nil || log.Total != 0 || log.Items == nil {
		t.Errorf("channel b: %+v, %v", log, err)
	}
	var p *httpx.Problem
	if _, err := svc.Crawls(ctx, "nope", "", 1); !errors.As(err, &p) || p.Status != 422 {
		t.Errorf("unknown status: %v", err)
	}
}

func TestActivity(t *testing.T) {
	pool, ctx, exec := setup(t)
	exec(`INSERT INTO editors (email, name, password_hash) VALUES ('an@example.com', 'An', 'x')`)
	exec(`INSERT INTO bot_accounts (label, secret_ref) VALUES ('Bot 1', 'fb/bot-1')`)
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm G', 'https://www.facebook.com/groups/g')`)
	exec(`INSERT INTO news_sources (name, domain) VALUES ('VnExpress', 'vnexpress.net')`)
	exec(`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash, verify_status, ai_summary, search_folded)
	      VALUES ('p1', 'g', 'p1', 'https://x', 'published', now(), 'Quán phở bị tố', 'c', 'h', 'unverified', '', 't')`)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	audit := func(minute int, editor any, action, post, details string) {
		t.Helper()
		var postID any
		if post != "" {
			postID = post
		}
		exec(`INSERT INTO audit_log (editor_id, action, post_id, details, created_at) VALUES ($1, $2, $3, $4, $5)`,
			editor, action, postID, details, at.Add(time.Duration(minute)*time.Minute))
	}
	audit(1, 1, "state", "p1", `{"from":"draft","to":"published"}`)
	audit(2, nil, "state", "p1", `{"from":"draft","to":"rejected","auto":true}`)
	audit(3, 1, "update", "p1", `{"fields":["summary"]}`)
	audit(4, 1, "takedown", "p1", `{"status":"done"}`)
	audit(5, 1, "settings", "", `{"fields":["crawlEnabled"]}`)
	audit(6, 1, "channel.update", "", `{"channel":"g","active":true,"url":"https://www.facebook.com/groups/g","bot":1}`)
	audit(7, 1, "bot.update", "", `{"bot":1,"status":"active","secretRef":"fb/bot-1"}`)
	audit(8, 1, "news_source.create", "", `{"source":1,"domain":"vnexpress.net"}`)

	svc := NewService(pool, time.Now)
	all, err := svc.Activity(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 8 || all.Counts["posts"] != 3 || all.Counts["takedowns"] != 1 || all.Counts["settings"] != 4 {
		t.Errorf("total %d, counts %v", all.Total, all.Counts)
	}
	targets := []string{}
	for _, a := range all.Items[:3] {
		targets = append(targets, a.Target)
	}
	if want := []string{"VnExpress", "Bot 1", "Nhóm G"}; !equal(targets, want) {
		t.Errorf("targets of the newest actions = %v, want %v", targets, want)
	}

	posts, err := svc.Activity(ctx, "posts", 1)
	if err != nil || posts.Total != 3 || len(posts.Items) != 3 {
		t.Fatalf("posts: %+v, %v", posts, err)
	}
	auto := posts.Items[1]
	if auto.Editor != "" || auto.Action != "state" || auto.Post == nil || auto.Post.Title != "Quán phở bị tố" || auto.Post.State != "published" {
		t.Errorf("system rejection = %+v", auto)
	}
	if string(auto.Details) != `{"to": "rejected", "auto": true, "from": "draft"}` {
		t.Errorf("details = %s", auto.Details)
	}
	if posts.Items[0].Editor != "An" {
		t.Errorf("editor = %q", posts.Items[0].Editor)
	}

	takedowns, err := svc.Activity(ctx, "takedowns", 1)
	if err != nil || len(takedowns.Items) != 1 || takedowns.Items[0].Action != "takedown" {
		t.Errorf("takedowns: %+v, %v", takedowns, err)
	}
	var p *httpx.Problem
	if _, err := svc.Activity(ctx, "khac", 1); !errors.As(err, &p) {
		t.Errorf("unknown category: %v", err)
	}

	// The status filter: what each action did
	kinds := map[string][]string{}
	for _, a := range all.Items {
		kinds[a.Category] = append(kinds[a.Category], a.Kind)
	}
	if want := []string{"edited", "rejected", "published"}; !equal(kinds["posts"], want) {
		t.Errorf("post kinds = %v, want %v", kinds["posts"], want)
	}
	if want := []string{"news_source", "bot", "channel", "settings"}; !equal(kinds["settings"], want) {
		t.Errorf("settings kinds = %v, want %v", kinds["settings"], want)
	}
	for _, c := range []struct {
		category, kind string
		want           int
	}{{"posts", "rejected", 1}, {"posts", "edited", 1}, {"posts", "removed", 0}, {"takedowns", "done", 1}, {"settings", "bot", 1}} {
		log, err := svc.ActivityPage(ctx, c.category, c.kind, 1, PageSize, Range{})
		if err != nil || log.Total != c.want || len(log.Items) != c.want {
			t.Errorf("%s/%s: total %d, %d items, %v; want %d", c.category, c.kind, log.Total, len(log.Items), err, c.want)
		}
	}
	if _, err := svc.ActivityPage(ctx, "posts", "bot", 1, PageSize, Range{}); !errors.As(err, &p) {
		t.Errorf("a status of another log: %v", err)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPageSize(t *testing.T) {
	for in, want := range map[int]int{0: 1, -5: 1, 20: 20, 500: MaxPageSize} {
		if got := sizeOf(in); got != want {
			t.Errorf("sizeOf(%d) = %d, want %d", in, got, want)
		}
	}
	if sizeParam("") != PageSize || sizeParam("x") != PageSize || sizeParam("20") != 20 {
		t.Error("sizeParam")
	}
	// Page counts follow the size: 45 entries are 3 pages of 20, 1 of 50
	if clampPage(9, 45, 20) != 3 || clampPage(2, 45, 50) != 1 || clampPage(0, 0, 20) != 1 {
		t.Error("clampPage")
	}
}

func TestDateRange(t *testing.T) {
	pool, ctx, exec := setup(t)
	vn := time.FixedZone("ICT", 7*3600)
	day := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, vn) }
	exec(`INSERT INTO tracked_groups (id, name, url) VALUES ('a', 'Nhóm A', 'https://www.facebook.com/groups/a')`)
	exec(`INSERT INTO editors (email, name, password_hash) VALUES ('an@example.com', 'An', 'x')`)
	// One crawl and one action on Dec 1 (23:30), Dec 5, Dec 8 (00:10), Vietnam time
	for _, at := range []time.Time{day(1, 23).Add(30 * time.Minute), day(5, 12), day(8, 0).Add(10 * time.Minute)} {
		exec(`INSERT INTO automation_runs (kind, status, group_id, started_at, finished_at) VALUES ('crawl', 'succeeded', 'a', $1, $1)`, at)
		exec(`INSERT INTO audit_log (editor_id, action, details, created_at) VALUES (1, 'settings', '{"fields":["crawlEnabled"]}', $1)`, at)
	}
	svc := NewService(pool, func() time.Time { return day(9, 12) })

	for _, c := range []struct {
		from, to string
		want     int
	}{
		{"", "", 3},
		{"2026-12-02", "", 2},
		{"", "2026-12-01", 1}, // the whole last day, up to 23:59:59
		{"2026-12-05", "2026-12-05", 1},
		{"2026-12-02", "2026-12-07", 1},
		{"2026-12-08", "2026-12-08", 1}, // 00:10 Vietnam time is still Dec 7 in UTC
	} {
		rng, err := ParseRange(c.from, c.to)
		if err != nil {
			t.Fatalf("%s–%s: %v", c.from, c.to, err)
		}
		crawls, err := svc.CrawlsPage(ctx, "", "", 1, 50, rng)
		if err != nil || crawls.Total != c.want || len(crawls.Items) != c.want {
			t.Errorf("crawls %s–%s: total %d, items %d, %v; want %d", c.from, c.to, crawls.Total, len(crawls.Items), err, c.want)
		}
		activity, err := svc.ActivityPage(ctx, "settings", "", 1, 50, rng)
		if err != nil || activity.Total != c.want || len(activity.Items) != c.want {
			t.Errorf("activity %s–%s: total %d, items %d, %v; want %d", c.from, c.to, activity.Total, len(activity.Items), err, c.want)
		}
		// The per-category counts stay over all time
		if activity.Counts["settings"] != 3 {
			t.Errorf("counts = %v", activity.Counts)
		}
	}

	var p *httpx.Problem
	if _, err := ParseRange("08/12/2026", ""); !errors.As(err, &p) {
		t.Errorf("bad date: %v", err)
	}
	if _, err := ParseRange("2026-12-08", "2026-12-01"); !errors.As(err, &p) {
		t.Errorf("end before start: %v", err)
	}
}
