package monitor

import (
	"errors"
	"testing"
	"time"

	"dramadar-backend/internal/httpx"
)

func TestExportCrawls(t *testing.T) {
	pool, ctx, exec := setup(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	exec(`INSERT INTO bot_accounts (label, secret_ref) VALUES ('Bot 1', 'fb/bot-1')`)
	exec(`INSERT INTO tracked_groups (id, name, url, bot_account_id) VALUES ('a', 'Nhóm A', 'https://www.facebook.com/groups/a', 1)`)
	// More crawls than a page holds: an export has them all
	for i := range MaxPageSize + 5 {
		started := now.Add(-time.Duration(i+1) * time.Hour)
		exec(`INSERT INTO automation_runs (kind, status, group_id, bot_account_id, found, items, started_at, finished_at)
		      VALUES ('crawl', 'succeeded', 'a', 1, 4, 2, $1, $2)`, started, started.Add(42*time.Second))
	}
	exec(`INSERT INTO automation_runs (kind, status, group_id, message, started_at, finished_at)
	      VALUES ('crawl', 'failed', 'a', '=cmd', $1, $1)`, now.Add(-30*time.Minute))

	svc := NewService(pool, func() time.Time { return now })
	all, err := svc.ExportCrawls(ctx, "", "", Range{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != MaxPageSize+6 {
		t.Fatalf("exported %d crawls, want %d", len(all), MaxPageSize+6)
	}
	failed, err := svc.ExportCrawls(ctx, "failed", "", Range{})
	if err != nil || len(failed) != 1 {
		t.Fatalf("failed crawls = %d (%v), want 1", len(failed), err)
	}
	rows := CrawlRecords(all[:2])
	want := [][]string{
		{"2026-12-08T16:30:00+07:00", "2026-12-08T16:30:00+07:00", "failed", "Nhóm A", "https://www.facebook.com/groups/a", "", "0", "0", "0", "=cmd"},
		{"2026-12-08T16:00:00+07:00", "2026-12-08T16:00:42+07:00", "succeeded", "Nhóm A", "https://www.facebook.com/groups/a", "Bot 1", "4", "2", "42", ""},
	}
	for i := range want {
		if !equal(rows[i], want[i]) {
			t.Errorf("row %d = %q, want %q", i, rows[i], want[i])
		}
	}
	var p *httpx.Problem
	if _, err := svc.ExportCrawls(ctx, "bogus", "", Range{}); !errors.As(err, &p) {
		t.Errorf("unknown status: %v, want a problem", err)
	}
}

func TestExportActivity(t *testing.T) {
	pool, ctx, exec := setup(t)
	exec(`INSERT INTO editors (email, name, password_hash) VALUES ('an@example.com', 'An', 'x')`)
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	exec(`INSERT INTO audit_log (editor_id, action, details, created_at) VALUES (1, 'settings', '{"fields":["crawlEnabled"]}', $1)`, at)
	exec(`INSERT INTO audit_log (editor_id, action, details, created_at) VALUES (NULL, 'takedown', '{"status":"done"}', $1)`, at.Add(time.Minute))

	svc := NewService(pool, time.Now)
	items, err := svc.ExportActivity(ctx, "", "", Range{})
	if err != nil {
		t.Fatal(err)
	}
	rows := ActivityRecords(items)
	want := [][]string{
		{"2026-12-08T16:01:00+07:00", "takedowns", "done", SystemActor, "takedown", "", "", "", `{"status": "done"}`},
		{"2026-12-08T16:00:00+07:00", "settings", "settings", "An", "settings", "", "", "", `{"fields": ["crawlEnabled"]}`},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %q", rows)
	}
	for i := range want {
		if !equal(rows[i], want[i]) {
			t.Errorf("row %d = %q, want %q", i, rows[i], want[i])
		}
	}
	if got, err := svc.ExportActivity(ctx, "settings", "", Range{}); err != nil || len(got) != 1 {
		t.Errorf("settings only = %d (%v), want 1", len(got), err)
	}
	var p *httpx.Problem
	if _, err := svc.ExportActivity(ctx, "posts", "done", Range{}); !errors.As(err, &p) {
		t.Errorf("a kind of another category: %v, want a problem", err)
	}
}
