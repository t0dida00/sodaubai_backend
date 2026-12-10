// Package notify tells the editors, outside the admin, about what needs a
// person: a crawler account stopped, channels that keep failing to crawl,
// drafts about to be rejected, a takedown request, a post suggestion, and the
// outcome of every crawl. Messages go to the editors' Telegram chat. They
// carry counts, channel and bot names, admin links and, since 2026-12-09 at
// the owner's request, the titles (first line) of new relevant posts and of a
// post a takedown request is about: never more of a post's text, and never a
// requester's or participant's name.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
)

// Sender delivers one message.
type Sender interface {
	Send(ctx context.Context, text string) error
}

// TelegramURL is the Bot API base address.
const TelegramURL = "https://api.telegram.org"

// Telegram sends messages to one chat through a Telegram bot.
type Telegram struct {
	Token, ChatID string
	// URL is TelegramURL by default; tests point it at a fake.
	URL  string
	HTTP *http.Client
}

// Button is one button under a message; Data is what the bot gets back when
// it is pressed (at most 64 bytes, Telegram's limit).
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// Send posts text to the chat (sendMessage). The text is Telegram HTML: plain
// text must have &, < and > escaped (Once does it); <a href> makes a link.
func (t Telegram) Send(ctx context.Context, text string) error {
	return t.SendWith(ctx, text, nil)
}

// SendWith is Send with a row of buttons under the message (none when empty).
func (t Telegram) SendWith(ctx context.Context, text string, buttons []Button) error {
	body := map[string]any{"chat_id": t.ChatID, "text": text, "parse_mode": "HTML", "disable_web_page_preview": true}
	if len(buttons) > 0 {
		body["reply_markup"] = map[string]any{"inline_keyboard": [][]Button{buttons}}
	}
	return t.call(ctx, "sendMessage", body)
}

// Replace rewrites a message already sent (its text and its buttons), e.g. to
// show what a button did and to take the buttons away.
func (t Telegram) Replace(ctx context.Context, messageID int64, text string, buttons []Button) error {
	body := map[string]any{"chat_id": t.ChatID, "message_id": messageID, "text": text, "parse_mode": "HTML", "disable_web_page_preview": true}
	markup := map[string]any{"inline_keyboard": [][]Button{}}
	if len(buttons) > 0 {
		markup["inline_keyboard"] = [][]Button{buttons}
	}
	body["reply_markup"] = markup
	return t.call(ctx, "editMessageText", body)
}

// Answer closes the spinner on a pressed button, with a short notice.
func (t Telegram) Answer(ctx context.Context, callbackID, text string) error {
	return t.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": callbackID, "text": text})
}

// SetWebhook tells Telegram where to post the updates for this bot. Without
// it a button press reaches nobody, so the buttons look dead: Telegram only
// delivers presses to the address registered here (or to getUpdates, which we
// do not use). It is called again on every start, which is harmless — the
// address simply replaces the one held before, so a new token, a new secret
// or a new domain takes effect by itself.
//
// allowed limits what Telegram sends us; "callback_query" is the presses.
func (t Telegram) SetWebhook(ctx context.Context, url string) error {
	return t.call(ctx, "setWebhook", map[string]any{
		"url":             url,
		"allowed_updates": []string{"callback_query"},
	})
}

// call posts body to one of the bot API's methods.
func (t Telegram) call(ctx context.Context, method string, body map[string]any) error {
	base, client := t.URL, t.HTTP
	if base == "" {
		base = TelegramURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	encoded, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/bot"+t.Token+"/"+method, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		// The error names the URL, which holds the token: say less
		return fmt.Errorf("telegram: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("telegram: %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// Config is where and whether to send, read at every send so a change in the
// admin's settings applies at once.
type Config struct {
	Enabled       bool
	Token, ChatID string
	// SiteURL is the public address for links ("" sends messages without links).
	SiteURL string
}

// Ready says whether messages can be sent.
func (c Config) Ready() bool { return c.Enabled && c.Token != "" && c.ChatID != "" }

// ConfigSource reads the current configuration.
type ConfigSource func(ctx context.Context) (Config, error)

// Static is a configuration that never changes (tests, tools).
func Static(c Config) ConfigSource {
	return func(context.Context) (Config, error) { return c, nil }
}

// Service sends each event once, to the chat the configuration names. A nil
// *Service sends nothing, so features can call it whether or not it exists.
type Service struct {
	pool   *pgxpool.Pool
	config ConfigSource
	logger *slog.Logger
	// send delivers a message with a configuration (Telegram; a fake in tests).
	send func(ctx context.Context, cfg Config, text string) error
	// withButtons sends a message carrying buttons; tests replace it too.
	withButtons func(ctx context.Context, cfg Config, text string, buttons []Button) error
}

// NewService creates a Service sending through Telegram.
func NewService(pool *pgxpool.Pool, config ConfigSource, logger *slog.Logger) *Service {
	return &Service{
		pool: pool, config: config, logger: logger,
		send: func(ctx context.Context, cfg Config, text string) error {
			return Telegram{Token: cfg.Token, ChatID: cfg.ChatID}.Send(ctx, text)
		},
		withButtons: func(ctx context.Context, cfg Config, text string, buttons []Button) error {
			return Telegram{Token: cfg.Token, ChatID: cfg.ChatID}.SendWith(ctx, text, buttons)
		},
	}
}

// WithSender replaces how messages are delivered (tests). A sender that also
// takes buttons (ButtonSender) receives them.
func (s *Service) WithSender(sender Sender) *Service {
	s.send = func(ctx context.Context, _ Config, text string) error { return sender.Send(ctx, text) }
	s.withButtons = func(ctx context.Context, _ Config, text string, buttons []Button) error {
		if b, ok := sender.(ButtonSender); ok {
			return b.SendWith(ctx, text, buttons)
		}
		return sender.Send(ctx, text)
	}
	return s
}

// ButtonSender is a Sender that can also send buttons.
type ButtonSender interface {
	Sender
	SendWith(ctx context.Context, text string, buttons []Button) error
}

// OnceWithButtons is Once for a message carrying buttons (see Button): it is
// never split, so keep it short.
func (s *Service) OnceWithButtons(ctx context.Context, key, text string, buttons []Button) {
	s.once(ctx, key, func(cfg Config) error { return s.withButtons(ctx, cfg, text, buttons) })
}

func withLink(cfg Config, text, path string) string {
	if cfg.SiteURL == "" || path == "" {
		return text
	}
	return text + "\n" + strings.TrimRight(cfg.SiteURL, "/") + path
}

// Settings are the notification settings as they are now (the chat to accept
// presses from, the token to answer with).
func (s *Service) Settings(ctx context.Context) (Config, error) {
	if s == nil {
		return Config{}, nil
	}
	return s.config(ctx)
}

// Once sends text, with the link of the admin path when there is a site
// address, unless the event named key was announced already. Nothing is sent
// or remembered while notifications are off or not set up. A failed send is
// logged and forgotten, so a later call tries again.
func (s *Service) Once(ctx context.Context, key, text, path string) {
	s.OnceBuilt(ctx, key, func(site string) string { return html.EscapeString(withLink(Config{SiteURL: site}, text, path)) })
}

// OnceBuilt is Once for a message that needs the site address itself (several
// links, e.g. one per post): build gets it ("" when not set) and returns the
// whole text as Telegram HTML (escape what is plain text: html.EscapeString).
func (s *Service) OnceBuilt(ctx context.Context, key string, build func(siteURL string) string) {
	s.once(ctx, key, func(cfg Config) error {
		for i, part := range Split(build(strings.TrimRight(cfg.SiteURL, "/")), MaxMessage) {
			if err := s.send(ctx, cfg, part); err != nil {
				// Nothing went out yet: a later call tries again. Part of it went out: it is not repeated.
				if i > 0 {
					s.logger.WarnContext(ctx, "notification partly sent", "key", key, "part", i+1, "err", err)
					return nil
				}
				return err
			}
		}
		return nil
	})
}

// once claims the event named key and delivers it with send; a failed send
// releases the claim, so a later call tries again. Nothing is sent or
// remembered while notifications are off or not set up.
func (s *Service) once(ctx context.Context, key string, send func(cfg Config) error) {
	if s == nil {
		return
	}
	cfg, err := s.config(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "notification settings", "err", err)
		return
	}
	if !cfg.Ready() {
		return
	}
	q := sqlc.New(s.pool)
	n, err := q.ClaimNotification(ctx, key)
	if err != nil {
		s.logger.ErrorContext(ctx, "notification", "key", key, "err", err)
		return
	}
	if n == 0 {
		return
	}
	if err := send(cfg); err != nil {
		s.logger.WarnContext(ctx, "notification not sent", "key", key, "err", err)
		if err := q.ReleaseNotification(ctx, key); err != nil {
			s.logger.ErrorContext(ctx, "notification", "key", key, "err", err)
		}
	}
}

// MaxMessage is the most characters sent in one Telegram message (its limit
// is 4096; some room is kept).
const MaxMessage = 4000

// Split cuts text into messages of at most max characters, between lines (a
// single longer line is cut where it must).
func Split(text string, max int) []string {
	var parts []string
	var cur strings.Builder
	n := 0
	flush := func() {
		if n > 0 {
			parts = append(parts, cur.String())
			cur.Reset()
			n = 0
		}
	}
	for _, line := range strings.Split(text, "\n") {
		runes := []rune(line)
		for len(runes) > max {
			flush()
			parts = append(parts, string(runes[:max]))
			runes = runes[max:]
		}
		if n > 0 && n+1+len(runes) > max {
			flush()
		}
		if n > 0 {
			cur.WriteByte('\n')
			n++
		}
		cur.WriteString(string(runes))
		n += len(runes)
	}
	flush()
	return parts
}

// Test sends a test message now, with the current configuration (even when
// switched off, so an editor can check it before turning it on).
func (s *Service) Test(ctx context.Context) error {
	cfg, err := s.config(ctx)
	if err != nil {
		return err
	}
	if cfg.Token == "" || cfg.ChatID == "" {
		return httpx.Invalid("Save the bot token and the chat ID before sending a test")
	}
	if err := s.send(ctx, cfg, html.EscapeString(withLink(cfg, "Sổ Đầu Bài: test message. Notifications for the editors will be sent here.", "/admin"))); err != nil {
		return httpx.Invalid("Telegram did not accept the message: %s", telegramReason(err))
	}
	return nil
}

// telegramReason turns a send error into a short Vietnamese reason.
func telegramReason(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "401"):
		return "wrong token"
	case strings.Contains(msg, "chat not found"), strings.Contains(msg, "400"):
		return "chat not found; add the bot to the group (or message the bot first) and check the chat ID"
	case strings.Contains(msg, "403"):
		return "the bot may not post in this chat"
	default:
		return "cannot reach Telegram"
	}
}

// Register mounts POST /admin/settings/telegram-test (editors only); nothing
// when svc is nil.
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	if svc == nil {
		return
	}
	r.Handle(http.MethodPost, "/admin/settings/telegram-test", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		httpx.Respond(w, req, logger, map[string]bool{"ok": true}, svc.Test(req.Context()))
	}))
}
