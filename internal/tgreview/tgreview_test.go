package tgreview

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/review"
)

const chatID = "-1001234567890"

// telegram records the bot API calls instead of making them.
type telegram struct {
	calls []string
	body  []map[string]any
}

func (tg *telegram) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		tg.calls = append(tg.calls, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		tg.body = append(tg.body, body)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setup(t *testing.T) (*pgxpool.Pool, *Service, *telegram) {
	t.Helper()
	pool := dbtest.New(t)
	ctx := context.Background()
	for _, sql := range []string{
		`INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`,
		`INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
		                    verify_status, ai_summary, search_folded)
		 VALUES ('p1', 'g', 'p1', 'https://example.com/p', 'draft', now(), 'Tiêu đề', 'c', 'h', 'unverified', '', 't')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	tg := &telegram{}
	srv := tg.server(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	n := notify.NewService(pool, notify.Static(notify.Config{Enabled: true, Token: "t", ChatID: chatID, SiteURL: "https://site.example"}), logger)
	svc := NewService(review.NewService(pool), n, logger)
	svc.URL = srv.URL
	return pool, svc, tg
}

// press is an update as Telegram sends it when a button is pressed.
func press(data, chat string) []byte {
	return []byte(fmt.Sprintf(`{"update_id":1,"callback_query":{"id":"cb1","from":{"id":42,"is_bot":false,"first_name":"Khoa"},
		"chat_instance":"x","data":%q,"message":{"message_id":7,"date":1,"text":"📝 Tiêu đề","chat":{"id":%s,"type":"group"}}}}`, data, chat))
}

func stateOf(t *testing.T, pool *pgxpool.Pool, id string) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(context.Background(), `SELECT state FROM posts WHERE id = $1`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestPublishFromTheChat(t *testing.T) {
	pool, svc, tg := setup(t)
	ctx := context.Background()
	if err := svc.Handle(ctx, press("pub:p1", chatID)); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, pool, "p1"); got != review.StatePublished {
		t.Fatalf("state = %s, want published", got)
	}
	// The press is answered and its message rewritten without buttons, so it cannot be pressed again
	if len(tg.calls) != 2 || tg.calls[0] != "answerCallbackQuery" || tg.calls[1] != "editMessageText" {
		t.Fatalf("calls = %v", tg.calls)
	}
	if text, _ := tg.body[1]["text"].(string); !strings.Contains(text, "Published from Telegram") {
		t.Errorf("message = %q", text)
	}
	markup, _ := tg.body[1]["reply_markup"].(map[string]any)
	if rows, _ := markup["inline_keyboard"].([]any); len(rows) != 0 {
		t.Errorf("the buttons are still there: %v", markup)
	}

	// The history records it as the system's, with no editor
	var editor *int64
	var details []byte
	if err := pool.QueryRow(ctx, `SELECT editor_id, details FROM audit_log WHERE post_id = 'p1' AND action = 'state'`).Scan(&editor, &details); err != nil {
		t.Fatal(err)
	}
	if editor != nil {
		t.Errorf("editor = %v, want none (the system)", *editor)
	}
	if !strings.Contains(string(details), `"to": "published"`) || !strings.Contains(string(details), `"via": "telegram"`) {
		t.Errorf("details = %s", details)
	}
}

func TestRejectFromTheChat(t *testing.T) {
	pool, svc, _ := setup(t)
	if err := svc.Handle(context.Background(), press("rej:p1", chatID)); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, pool, "p1"); got != review.StateRejected {
		t.Errorf("state = %s, want rejected", got)
	}
}

func TestAnotherChatChangesNothing(t *testing.T) {
	pool, svc, tg := setup(t)
	if err := svc.Handle(context.Background(), press("pub:p1", "-100999")); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, pool, "p1"); got != review.StateDraft {
		t.Errorf("state = %s, want draft: only the chat in the settings may press", got)
	}
	if len(tg.calls) != 0 {
		t.Errorf("the bot answered another chat: %v", tg.calls)
	}
}

func TestAPostAlreadyHandledSaysSo(t *testing.T) {
	pool, svc, tg := setup(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE posts SET state = 'published' WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, press("pub:p1", chatID)); err != nil {
		t.Fatal(err)
	}
	if text, _ := tg.body[0]["text"].(string); !strings.Contains(text, "Already handled") {
		t.Errorf("answer = %q", text)
	}
	// An unknown post says so too
	tg.calls, tg.body = nil, nil
	if err := svc.Handle(ctx, press("pub:khong-co", chatID)); err != nil {
		t.Fatal(err)
	}
	if text, _ := tg.body[0]["text"].(string); !strings.Contains(text, "gone") {
		t.Errorf("unknown post: %q", text)
	}
}

func TestOtherUpdatesAreIgnored(t *testing.T) {
	_, svc, tg := setup(t)
	ctx := context.Background()
	for _, body := range []string{`{"update_id":1,"message":{"text":"hello"}}`, `not json`, `{"update_id":1,"callback_query":{"id":"x","data":"pub:p1"}}`} {
		if err := svc.Handle(ctx, []byte(body)); err != nil {
			t.Errorf("%s: %v", body, err)
		}
	}
	if len(tg.calls) != 0 {
		t.Errorf("the bot answered something it should ignore: %v", tg.calls)
	}
}

func TestButtonsCarryThePostID(t *testing.T) {
	buttons := Buttons("fb-123")
	if len(buttons) != 2 || buttons[0].Data != "pub:fb-123" || buttons[1].Data != "rej:fb-123" {
		t.Errorf("buttons = %+v", buttons)
	}
	for _, b := range buttons {
		if len(b.Data) > 64 { // Telegram's limit
			t.Errorf("callback data too long: %q", b.Data)
		}
	}
}
