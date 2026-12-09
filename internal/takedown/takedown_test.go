package takedown

import (
	"context"
	"errors"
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
	for _, sql := range []string{
		`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`,
		`INSERT INTO editors (email, name, password_hash) VALUES ('e@example.com', 'Biên tập viên', 'x')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct{ id, state string }{{"live", "published"}, {"draft", "draft"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                                verify_status, ai_summary, search_folded)
		      VALUES ($1, 'g', $1, 'https://example.com/p', $2::post_state, now(), 'Tiêu đề '||$1, 'c', 'h', 'unverified', '', 't')`, p.id, p.state); err != nil {
			t.Fatal(err)
		}
	}
	var editor auth.Editor
	if err := pool.QueryRow(ctx, `SELECT id FROM editors`).Scan(&editor.ID); err != nil {
		t.Fatal(err)
	}
	out := &sent{}
	n := notify.NewService(pool, notify.Static(notify.Config{Enabled: true, Token: "t", ChatID: "c", SiteURL: "https://dramadar.example"}), slog.New(slog.NewTextHandler(io.Discard, nil))).WithSender(out)
	return pool, NewService(pool, n), out, editor
}

func valid() Input {
	return Input{PostID: "live", Name: " Nguyễn Văn A ", Contact: "a@example.com", Relation: "named", Reason: "Bài viết nêu tên tôi và thông tin sai sự thật."}
}

func TestCreateValidatesAndNotifies(t *testing.T) {
	_, svc, out, _ := setup(t)
	ctx := context.Background()

	for name, change := range map[string]func(*Input){
		"no name":      func(in *Input) { in.Name = "  " },
		"no contact":   func(in *Input) { in.Contact = "a" },
		"bad relation": func(in *Input) { in.Relation = "hacker" },
		"short reason": func(in *Input) { in.Reason = "sai" },
		"long reason":  func(in *Input) { in.Reason = strings.Repeat("x", 2001) },
	} {
		in := valid()
		change(&in)
		var p *httpx.Problem
		if _, err := svc.Create(ctx, in); !errors.As(err, &p) || p.Status != 422 {
			t.Errorf("%s: %v, want a 422 problem", name, err)
		}
	}
	// Only a published post can be the subject of a request
	for _, id := range []string{"draft", "missing"} {
		in := valid()
		in.PostID = id
		var p *httpx.Problem
		if _, err := svc.Create(ctx, in); !errors.As(err, &p) || p.Status != 404 {
			t.Errorf("post %s: %v, want 404", id, err)
		}
	}

	id, err := svc.Create(ctx, valid())
	if err != nil || id == 0 {
		t.Fatalf("Create = %d, %v", id, err)
	}
	list, err := svc.List(ctx, "open")
	if err != nil || len(list.Items) != 1 || list.Counts["open"] != 1 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	r := list.Items[0]
	if r.Name != "Nguyễn Văn A" || r.PostTitle != "Tiêu đề live" || r.PostState != "published" || r.Status != "open" {
		t.Errorf("request = %+v", r)
	}
	// One message, with a link to the admin and nothing about the requester or the post
	if len(out.msgs) != 1 || !strings.Contains(out.msgs[0], "https://dramadar.example/admin/takedowns") ||
		strings.Contains(out.msgs[0], "Nguyễn") || strings.Contains(out.msgs[0], "Tiêu đề") {
		t.Errorf("messages = %q", out.msgs)
	}
}

func TestHandleAndPurge(t *testing.T) {
	pool, svc, _, editor := setup(t)
	ctx := context.Background()
	id, err := svc.Create(ctx, valid())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetStatus(ctx, editor, id, Update{Status: "maybe"}); err == nil {
		t.Error("an unknown status was accepted")
	}
	if err := svc.SetStatus(ctx, editor, id+100, Update{Status: "done"}); err == nil {
		t.Error("a missing request was updated")
	}
	if err := svc.SetStatus(ctx, editor, id, Update{Status: "done", Note: " Đã gỡ bài "}); err != nil {
		t.Fatal(err)
	}
	list, _ := svc.List(ctx, "all")
	r := list.Items[0]
	if r.Status != "done" || r.Note != "Đã gỡ bài" || r.HandledBy != "Biên tập viên" || r.HandledAt == nil || list.Counts["done"] != 1 {
		t.Errorf("handled request = %+v, counts %v", r, list.Counts)
	}
	// The post's history records it
	var action string
	if err := pool.QueryRow(ctx, `SELECT action FROM audit_log WHERE post_id = 'live'`).Scan(&action); err != nil || action != "takedown" {
		t.Errorf("audit = %q, %v", action, err)
	}

	// Deleted 90 days after it was handled, not before; an open request stays
	open, _ := svc.Create(ctx, valid())
	if n, err := svc.Purge(ctx, time.Now().Add(89*24*time.Hour)); err != nil || n != 0 {
		t.Errorf("purge after 89 days = %d, %v", n, err)
	}
	if n, err := svc.Purge(ctx, time.Now().Add(91*24*time.Hour)); err != nil || n != 1 {
		t.Errorf("purge after 91 days = %d, %v", n, err)
	}
	if list, _ := svc.List(ctx, "all"); len(list.Items) != 1 || list.Items[0].ID != open {
		t.Errorf("left = %+v", list.Items)
	}
}

func TestCreateRefusesCode(t *testing.T) {
	_, svc, _, _ := setup(t)
	ctx := context.Background()
	for _, change := range []func(*Input){
		func(in *Input) { in.Name = "<script>alert(1)</script>" },
		func(in *Input) { in.Contact = `a@example.com" onmouseover="alert(1)` },
		func(in *Input) { in.Reason = "Bài này sai <img src=x onerror=alert(1)> sự thật" },
		func(in *Input) { in.Reason = "Xem tại javascript:alert(document.cookie) nhé" },
	} {
		in := valid()
		change(&in)
		var p *httpx.Problem
		if _, err := svc.Create(ctx, in); !errors.As(err, &p) || p.Status != 422 || p.Message != httpx.MsgCode {
			t.Errorf("%+v: %v, want 422 %q", in, err, httpx.MsgCode)
		}
	}
}
