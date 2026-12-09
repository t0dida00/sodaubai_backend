package postrequest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/httpx"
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

func setup(t *testing.T) (*pgxpool.Pool, *Service, *sent, auth.Editor) {
	t.Helper()
	pool := dbtest.New(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO editors (email, name, password_hash) VALUES ('e@example.com', 'Biên tập viên', 'x')`); err != nil {
		t.Fatal(err)
	}
	var editor auth.Editor
	if err := pool.QueryRow(ctx, `SELECT id FROM editors`).Scan(&editor.ID); err != nil {
		t.Fatal(err)
	}
	out := &sent{}
	n := notify.NewService(pool, notify.Static(notify.Config{Enabled: true, Token: "t", ChatID: "c", SiteURL: "https://site.example"}), slog.New(slog.NewTextHandler(io.Discard, nil))).WithSender(out)
	return pool, NewService(pool, n), out, editor
}

func invalid(t *testing.T, err error) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Status != 422 {
		t.Errorf("error = %v, want a validation problem", err)
	}
}

func TestCreateChecksTheFormAndTellsTheEditors(t *testing.T) {
	_, svc, out, _ := setup(t)
	ctx := context.Background()
	for _, in := range []Input{
		{URL: ""},
		{URL: "facebook.com/groups/a/posts/1"},
		{URL: "javascript:alert(1)"},
		{URL: "https://user:pw@example.com/x"},
		{URL: "https://www.facebook.com/x", Email: "not-an-email"},
		{URL: "https://www.facebook.com/x", Email: "An <an@example.com>"},
		{URL: "https://www.facebook.com/x", Note: strings.Repeat("a", 2001)},
		{URL: "https://www.facebook.com/x", Name: strings.Repeat("a", 121)},
	} {
		_, err := svc.Create(ctx, "", in)
		invalid(t, err)
	}
	if len(out.msgs) != 0 {
		t.Fatalf("a refused form sent %v", out.msgs)
	}

	// Name and email are optional; what was typed is kept trimmed
	id, err := svc.Create(ctx, "", Input{URL: "  https://www.facebook.com/groups/a/posts/1  ", Note: " Vụ này đang hot "})
	if err != nil || id == 0 {
		t.Fatalf("create = %d, %v", id, err)
	}
	if _, err := svc.Create(ctx, "", Input{URL: "https://vnexpress.net/bai-viet", Name: "An", Email: "an@example.com"}); err != nil {
		t.Fatal(err)
	}
	// The editors are told once for the hour, never with the link sent
	if len(out.msgs) != 1 || strings.Contains(out.msgs[0], "facebook") || !strings.Contains(out.msgs[0], "/admin/requests") {
		t.Errorf("notifications = %v; want one, linking to the admin, never the link sent", out.msgs)
	}

	list, err := svc.List(ctx, "open", 1)
	if err != nil || list.Total != 2 || list.Counts["open"] != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if first := list.Items[1]; first.URL != "https://www.facebook.com/groups/a/posts/1" || first.Note != "Vụ này đang hot" || first.Name != "" {
		t.Errorf("stored = %+v", first)
	}
}

func TestDecideInBulkAndPurge(t *testing.T) {
	pool, svc, _, editor := setup(t)
	ctx := context.Background()
	var ids []int64
	for i := range 3 {
		id, err := svc.Create(ctx, "", Input{URL: fmt.Sprintf("https://www.facebook.com/x/%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	n, err := svc.Decide(ctx, editor, Decision{IDs: ids[:2], Status: "done"})
	if err != nil || n != 2 {
		t.Fatalf("decide = %d, %v", n, err)
	}
	list, _ := svc.List(ctx, "done", 1)
	if list.Total != 2 || list.Counts["open"] != 1 || list.Items[0].HandledBy != "Biên tập viên" || list.Items[0].HandledAt == nil {
		t.Errorf("done = %+v", list)
	}
	// Opening one again clears who handled it
	if _, err := svc.Decide(ctx, editor, Decision{IDs: ids[:1], Status: "open"}); err != nil {
		t.Fatal(err)
	}
	if list, _ = svc.List(ctx, "open", 1); list.Total != 2 || list.Items[1].HandledAt != nil || list.Items[1].HandledBy != "" {
		t.Errorf("reopened = %+v", list)
	}

	_, err = svc.Decide(ctx, editor, Decision{IDs: ids, Status: "archived"})
	invalid(t, err)
	_, err = svc.Decide(ctx, editor, Decision{Status: "done"})
	invalid(t, err)
	var p *httpx.Problem
	if _, err := svc.Decide(ctx, editor, Decision{IDs: []int64{999}, Status: "done"}); !errors.As(err, &p) || p.Status != 404 {
		t.Errorf("unknown request: %v", err)
	}
	_, err = svc.List(ctx, "archived", 1)
	invalid(t, err)

	// Handled requests go Retention after they were handled; open ones stay
	if _, err := pool.Exec(ctx, `UPDATE post_requests SET handled_at = now() - interval '91 days' WHERE status = 'done'`); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.Purge(ctx, time.Now()); err != nil || n != 1 {
		t.Errorf("purge = %d, %v", n, err)
	}
}

func TestPages(t *testing.T) {
	_, svc, _, _ := setup(t)
	ctx := context.Background()
	for i := range PageSize + 3 {
		if _, err := svc.Create(ctx, "", Input{URL: fmt.Sprintf("https://www.facebook.com/x/%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	second, err := svc.List(ctx, "all", 2)
	if err != nil || len(second.Items) != 3 || second.Page != 2 || second.Total != PageSize+3 {
		t.Fatalf("page 2 = %d items, page %d, total %d, %v", len(second.Items), second.Page, second.Total, err)
	}
	// An out-of-range page shows the last one
	if far, _ := svc.List(ctx, "all", 9); far.Page != 2 {
		t.Errorf("page 9 → %d", far.Page)
	}
}

func TestOpenRequestsAreDismissedAfterADay(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	now := time.Now()
	for _, hours := range []int{25, 23} {
		if _, err := pool.Exec(ctx, `INSERT INTO post_requests (url, created_at) VALUES ('https://www.facebook.com/x', $1)`, now.Add(-time.Duration(hours)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	open, _ := svc.List(ctx, "open", 1)
	if len(open.Items) != 2 || open.Items[0].ExpiresAt == nil || !open.Items[0].ExpiresAt.Equal(open.Items[0].CreatedAt.Add(Patience)) {
		t.Fatalf("open requests show when they expire: %+v", open.Items)
	}

	if n, err := svc.DismissStale(ctx, now); err != nil || n != 1 {
		t.Fatalf("dismissed %d, %v; want the one sent 25 hours ago", n, err)
	}
	dismissed, _ := svc.List(ctx, "dismissed", 1)
	if len(dismissed.Items) != 1 || dismissed.Items[0].HandledBy != "" || dismissed.Items[0].HandledAt == nil || dismissed.Items[0].ExpiresAt != nil {
		t.Errorf("dismissed by the system = %+v", dismissed.Items)
	}
	// Retention (90 days) later it is gone; the one still open stays
	if n, err := svc.Purge(ctx, now.Add(Retention+time.Minute)); err != nil || n != 1 {
		t.Errorf("purge = %d, %v", n, err)
	}
	if left, _ := svc.List(ctx, "all", 1); left.Total != 1 || left.Items[0].Status != "open" {
		t.Errorf("left = %+v", left)
	}
}

func TestSpamProtection(t *testing.T) {
	_, svc, out, _ := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	tooMany := func(err error) bool {
		var p *httpx.Problem
		return errors.As(err, &p) && p.Status == 429
	}

	// A bot filling the hidden field is answered as if stored, and nothing is stored or announced
	if id, err := svc.Create(ctx, "203.0.113.9", Input{URL: "https://spam.example/a", Website: "https://spam.example"}); err != nil || id != 0 {
		t.Errorf("bot form = %d, %v", id, err)
	}
	// A link already waiting is kept once
	first, err := svc.Create(ctx, "198.51.100.7", Input{URL: "https://www.facebook.com/p/1"})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := svc.Create(ctx, "198.51.100.8", Input{URL: " https://www.facebook.com/p/1 "}); err != nil || again != first {
		t.Errorf("same link again = %d, %v; want the waiting request %d", again, err, first)
	}

	// One visitor: PerClientPerDay suggestions in 24 hours, then refused; another visitor is not affected
	for i := range PerClientPerDay {
		if _, err := svc.Create(ctx, "203.0.113.9", Input{URL: fmt.Sprintf("https://www.facebook.com/s/%d", i)}); err != nil {
			t.Fatalf("suggestion %d: %v", i+1, err)
		}
	}
	if _, err := svc.Create(ctx, "203.0.113.9", Input{URL: "https://www.facebook.com/s/x"}); !tooMany(err) {
		t.Errorf("over the daily limit: %v, want 429", err)
	}
	if _, err := svc.Create(ctx, "192.0.2.1", Input{URL: "https://www.facebook.com/other"}); err != nil {
		t.Errorf("another visitor: %v", err)
	}
	now = now.Add(24*time.Hour + time.Minute)
	if _, err := svc.Create(ctx, "203.0.113.9", Input{URL: "https://www.facebook.com/next-day"}); err != nil {
		t.Errorf("the next day: %v", err)
	}

	list, _ := svc.List(ctx, "open", 1)
	if list.Total != PerClientPerDay+3 {
		t.Errorf("open requests = %d, want %d", list.Total, PerClientPerDay+3)
	}
	// Told once for the first hour, once for the next day's hour
	if len(out.msgs) != 2 {
		t.Errorf("notifications = %v, want one per hour", out.msgs)
	}
}

func TestOpenRequestsAreCapped(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO post_requests (url) SELECT 'https://www.facebook.com/f/' || n FROM generate_series(1, $1) n`, MaxOpen); err != nil {
		t.Fatal(err)
	}
	var p *httpx.Problem
	if _, err := svc.Create(ctx, "", Input{URL: "https://www.facebook.com/one-more"}); !errors.As(err, &p) || p.Status != 429 {
		t.Errorf("past MaxOpen: %v, want 429", err)
	}
}

func TestCreateRefusesCode(t *testing.T) {
	_, svc, out, _ := setup(t)
	ctx := context.Background()
	for _, in := range []Input{
		{URL: "https://www.facebook.com/x/<script>alert(1)</script>"},
		{URL: "https://www.facebook.com/x", Note: "<iframe src=//evil.example></iframe>"},
		{URL: "https://www.facebook.com/x", Name: "<b onclick=alert(1)>An</b>"},
	} {
		var p *httpx.Problem
		if _, err := svc.Create(ctx, "", in); !errors.As(err, &p) || p.Status != 422 || p.Message != httpx.MsgCode {
			t.Errorf("%+v: %v, want 422 %q", in, err, httpx.MsgCode)
		}
	}
	if len(out.msgs) != 0 {
		t.Errorf("refused forms sent %v", out.msgs)
	}
}
