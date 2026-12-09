// Package notify tells the editors, outside the admin, about what needs a
// person: a crawler account stopped, channels that keep failing to crawl,
// drafts about to be rejected, a takedown request. Messages go to a Telegram
// chat. They carry counts, channel and bot names and admin links only: never
// a post's text or the names of the people in it.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

// Send posts text to the chat (sendMessage).
func (t Telegram) Send(ctx context.Context, text string) error {
	base, client := t.URL, t.HTTP
	if base == "" {
		base = TelegramURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	body, _ := json.Marshal(map[string]any{"chat_id": t.ChatID, "text": text, "disable_web_page_preview": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/bot"+t.Token+"/sendMessage", bytes.NewReader(body))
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
}

// NewService creates a Service sending through Telegram.
func NewService(pool *pgxpool.Pool, config ConfigSource, logger *slog.Logger) *Service {
	return &Service{pool: pool, config: config, logger: logger, send: func(ctx context.Context, cfg Config, text string) error {
		return Telegram{Token: cfg.Token, ChatID: cfg.ChatID}.Send(ctx, text)
	}}
}

// WithSender replaces how messages are delivered (tests).
func (s *Service) WithSender(sender Sender) *Service {
	s.send = func(ctx context.Context, _ Config, text string) error { return sender.Send(ctx, text) }
	return s
}

func withLink(cfg Config, text, path string) string {
	if cfg.SiteURL == "" || path == "" {
		return text
	}
	return text + "\n" + strings.TrimRight(cfg.SiteURL, "/") + path
}

// Once sends text, with the link of the admin path when there is a site
// address, unless the event named key was announced already. Nothing is sent
// or remembered while notifications are off or not set up. A failed send is
// logged and forgotten, so a later call tries again.
func (s *Service) Once(ctx context.Context, key, text, path string) {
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
	if err := s.send(ctx, cfg, withLink(cfg, text, path)); err != nil {
		s.logger.WarnContext(ctx, "notification not sent", "key", key, "err", err)
		if err := q.ReleaseNotification(ctx, key); err != nil {
			s.logger.ErrorContext(ctx, "notification", "key", key, "err", err)
		}
	}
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
	if err := s.send(ctx, cfg, withLink(cfg, "Sổ Đầu Bài: test message. Notifications for the editors will be sent here.", "/admin")); err != nil {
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
