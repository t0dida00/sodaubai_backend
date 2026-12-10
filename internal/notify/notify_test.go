package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dramadar-backend/internal/db/dbtest"
)

func TestTelegramSend(t *testing.T) {
	var got map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got["chat_id"] == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"description":"chat not found"}`)
		}
	}))
	defer srv.Close()

	tg := Telegram{Token: "123:abc", ChatID: "-100", URL: srv.URL}
	if err := tg.Send(context.Background(), "Xin chào"); err != nil {
		t.Fatal(err)
	}
	if path != "/bot123:abc/sendMessage" || got["chat_id"] != "-100" || got["text"] != "Xin chào" || got["parse_mode"] != "HTML" {
		t.Errorf("request = %s %v", path, got)
	}
	tg.ChatID = "bad"
	if err := tg.Send(context.Background(), "x"); err == nil {
		t.Error("an error answer was taken as sent")
	}
	// A transport error does not leak the token through the URL
	tg.URL = "http://127.0.0.1:1"
	if err := tg.Send(context.Background(), "x"); err == nil || strings.Contains(err.Error(), "123:abc") {
		t.Errorf("transport error = %v", err)
	}
}

type fake struct {
	msgs []string
	fail bool
}

func (f *fake) Send(_ context.Context, text string) error {
	if f.fail {
		return errors.New("down")
	}
	f.msgs = append(f.msgs, text)
	return nil
}

func TestOnceSendsEachEventOnce(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	f := &fake{}
	cfg := Config{Enabled: true, Token: "t", ChatID: "c", SiteURL: "https://d.example/"}
	s := NewService(pool, func(context.Context) (Config, error) { return cfg, nil }, slog.New(slog.NewTextHandler(io.Discard, nil))).WithSender(f)

	s.Once(ctx, "a", "một", "")
	s.Once(ctx, "a", "một lần nữa", "")
	s.Once(ctx, "b", "hai", "/admin")
	if len(f.msgs) != 2 || f.msgs[1] != "hai\nhttps://d.example/admin" {
		t.Errorf("messages = %q", f.msgs)
	}
	// A failed send is tried again next time
	f.fail = true
	s.Once(ctx, "c", "ba", "")
	f.fail = false
	s.Once(ctx, "c", "ba", "")
	if len(f.msgs) != 3 {
		t.Errorf("after a failure: %q", f.msgs)
	}
	// Switched off or not set up: nothing is sent, nor remembered (it goes out once set up)
	cfg.Enabled = false
	s.Once(ctx, "d", "bốn", "")
	cfg = Config{Enabled: true, Token: "t"}
	s.Once(ctx, "d", "bốn", "")
	if len(f.msgs) != 3 {
		t.Errorf("sent while off: %q", f.msgs)
	}
	cfg = Config{Enabled: true, Token: "t", ChatID: "c"}
	s.Once(ctx, "d", "bốn", "")
	if len(f.msgs) != 4 {
		t.Errorf("not sent once set up: %q", f.msgs)
	}
	// Without a service nothing happens
	var none *Service
	none.Once(ctx, "e", "x", "")
}

func TestTestMessage(t *testing.T) {
	f := &fake{}
	cfg := Config{Token: "t", ChatID: "c"} // a test is sent even while switched off
	s := NewService(nil, func(context.Context) (Config, error) { return cfg, nil }, slog.New(slog.NewTextHandler(io.Discard, nil))).WithSender(f)
	if err := s.Test(context.Background()); err != nil || len(f.msgs) != 1 || !strings.Contains(f.msgs[0], "test message") {
		t.Errorf("Test = %v, %q", err, f.msgs)
	}
	cfg.ChatID = ""
	if err := s.Test(context.Background()); err == nil {
		t.Error("a test was sent without a chat id")
	}
	cfg.ChatID = "c"
	f.fail = true
	if err := s.Test(context.Background()); err == nil || !strings.Contains(err.Error(), "Telegram did not accept the message") {
		t.Errorf("failed test = %v", err)
	}
}

func TestSplitCutsBetweenLines(t *testing.T) {
	if got := Split("a\nbb\nccc", 5); len(got) != 2 || got[0] != "a\nbb" || got[1] != "ccc" {
		t.Errorf("split = %q", got)
	}
	if got := Split("short", 100); len(got) != 1 || got[0] != "short" {
		t.Errorf("split = %q", got)
	}
	// A single line longer than the limit is cut where it must
	if got := Split("abcdefgh", 3); len(got) != 3 || got[0] != "abc" || got[2] != "gh" {
		t.Errorf("split = %q", got)
	}
}

// A button press only reaches us if Telegram has been told where to post it.
func TestSetWebhookTellsTelegramTheAddress(t *testing.T) {
	var path string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()

	tg := Telegram{Token: "123:abc", ChatID: "-100", URL: srv.URL}
	if err := tg.SetWebhook(context.Background(), "https://site.vn/api/telegram/s3cr3t"); err != nil {
		t.Fatal(err)
	}
	if path != "/bot123:abc/setWebhook" {
		t.Fatalf("path = %q", path)
	}
	if got["url"] != "https://site.vn/api/telegram/s3cr3t" {
		t.Fatalf("url = %v", got["url"])
	}
	// Only the presses: we do not want every message in the chat
	allowed, _ := got["allowed_updates"].([]any)
	if len(allowed) != 1 || allowed[0] != "callback_query" {
		t.Fatalf("allowed_updates = %v", got["allowed_updates"])
	}
}
