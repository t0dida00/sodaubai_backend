// Package setting holds the operational settings editors change in the admin
// UI. Each field is stored as one row of the settings table (key = JSON field
// name); fields never saved take their default.
package setting

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
)

// Settings are read by the workers (automation, crawl, analysis) and the API
// (search log retention, defaults for new channels).
type Settings struct {
	// AutomationEnabled pauses every worker when false.
	AutomationEnabled bool `json:"automationEnabled"`
	// CrawlEnabled pauses only the crawler.
	CrawlEnabled bool `json:"crawlEnabled"`
	// HFModel is the Hugging Face model id the analyzer calls, e.g. "org/model".
	HFModel string `json:"hfModel"`
	// DefaultCrawlIntervalMinutes prefills the interval of a new channel.
	DefaultCrawlIntervalMinutes int `json:"defaultCrawlIntervalMinutes"`
	// SearchLogRetentionDays: anonymous search keywords older than this are deleted.
	SearchLogRetentionDays int `json:"searchLogRetentionDays"`
	// TelegramEnabled turns the editors' Telegram notifications on or off
	// (they also need a bot token and a chat id).
	TelegramEnabled bool `json:"telegramEnabled"`
	// TelegramChatID is the chat or group the notifications go to, e.g. "-1001234567890".
	TelegramChatID string `json:"telegramChatId"`
	// SiteURL is the public address of the site, for the links in notifications, e.g. "https://dramadar.vn".
	SiteURL string `json:"siteUrl"`
	// CheckPlatforms are the platforms a suggested link may be read from with
	// "Check" on a post request. A link on any other site is refused before a
	// browser is opened, so an editor is told at once rather than waiting out a
	// fetch that could never work. Only the platforms the crawler can actually
	// read may be listed (Platforms).
	CheckPlatforms []string `json:"checkPlatforms"`
}

// Platforms are the sites the crawler can read, which is what CheckPlatforms
// may hold. Adding one here is not enough on its own: it also needs a reader
// (crawler.ParseThreadsURL and the like).
var Platforms = []string{"facebook", "threads"}

// KnownPlatform reports whether p is one of Platforms.
func KnownPlatform(p string) bool { return slices.Contains(Platforms, p) }

// TokenKey is the settings row holding the Telegram bot token. It is not a
// field of Settings: it is written on its own (SetTelegramToken) and never
// returned, only whether it is set.
const TokenKey = "telegramBotToken"

// Defaults are used for every field not stored yet.
func Defaults() Settings {
	return Settings{
		AutomationEnabled:           true,
		CrawlEnabled:                true,
		HFModel:                     "",
		DefaultCrawlIntervalMinutes: 120,
		SearchLogRetentionDays:      90,
		TelegramEnabled:             true,
		// Both platforms the crawler can read; an editor turns one off to refuse its links.
		CheckPlatforms: slices.Clone(Platforms),
	}
}

// Response is the body of GET/PUT /admin/settings.
type Response struct {
	Settings
	// UpdatedAt is the last time any setting was saved; nil if never.
	UpdatedAt *time.Time `json:"updatedAt"`
	// TelegramTokenSet says whether a bot token is saved (the token itself is never returned).
	TelegramTokenSet bool `json:"telegramTokenSet"`
}

var (
	chatIDRe = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$`)
	tokenRe  = regexp.MustCompile(`^[0-9]{5,12}:[A-Za-z0-9_-]{30,64}$`)
	siteRe   = regexp.MustCompile(`^https?://[^\s/?#]+$`)
)

var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Validate checks the ranges; messages are shown to the editor.
func (s Settings) Validate() error {
	if s.HFModel != "" && (utf8.RuneCountInString(s.HFModel) > 200 || !modelID.MatchString(s.HFModel)) {
		return httpx.Invalid("The model ID must look like organization/model, e.g. Qwen/Qwen2.5-7B-Instruct")
	}
	if s.DefaultCrawlIntervalMinutes < 15 || s.DefaultCrawlIntervalMinutes > 1440 {
		return httpx.Invalid("The crawl interval must be between 15 and 1440 minutes")
	}
	if s.SearchLogRetentionDays < 7 || s.SearchLogRetentionDays > 365 {
		return httpx.Invalid("Search keywords must be kept between 7 and 365 days")
	}
	if s.TelegramChatID != "" && !chatIDRe.MatchString(s.TelegramChatID) {
		return httpx.Invalid("Invalid chat ID, e.g. -1001234567890 or @channel_name")
	}
	if s.SiteURL != "" && !siteRe.MatchString(s.SiteURL) {
		return httpx.Invalid("The site address must look like https://domain, with no path after it")
	}
	for _, p := range s.CheckPlatforms {
		if !KnownPlatform(p) {
			return httpx.Invalid("Unknown platform: %s", p)
		}
	}
	return nil
}

// Service reads and writes the settings.
type Service struct {
	pool *pgxpool.Pool
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Get returns the current settings.
func (s *Service) Get(ctx context.Context) (Response, error) {
	rows, err := sqlc.New(s.pool).ListSettings(ctx)
	if err != nil {
		return Response{}, err
	}
	fields, err := toFields(Defaults())
	if err != nil {
		return Response{}, err
	}
	var updatedAt *time.Time
	for _, r := range rows {
		if _, known := fields[r.Key]; known { // ignore keys of removed settings
			fields[r.Key] = r.Value
		}
		if updatedAt == nil || r.UpdatedAt.After(*updatedAt) {
			t := r.UpdatedAt
			updatedAt = &t
		}
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return Response{}, err
	}
	settings := Defaults()
	if err := json.Unmarshal(b, &settings); err != nil {
		return Response{}, err
	}
	token, err := s.TelegramToken(ctx)
	if err != nil {
		return Response{}, err
	}
	return Response{Settings: settings, UpdatedAt: updatedAt, TelegramTokenSet: token != ""}, nil
}

// TelegramToken returns the saved bot token, "" when none. Only for sending:
// never put it in a response or a log.
func (s *Service) TelegramToken(ctx context.Context) (string, error) {
	rows, err := sqlc.New(s.pool).ListSettings(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.Key == TokenKey {
			var token string
			if err := json.Unmarshal(r.Value, &token); err != nil {
				return "", err
			}
			return token, nil
		}
	}
	return "", nil
}

// SetTelegramToken saves the bot token ("" removes it). The audit log records
// that it changed, not its value.
func (s *Service) SetTelegramToken(ctx context.Context, editor auth.Editor, token string) error {
	token = strings.TrimSpace(token)
	if token != "" && !tokenRe.MatchString(token) {
		return httpx.Invalid("Invalid token: get it from @BotFather, it looks like 123456789:AA…")
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if token == "" {
			if err := q.DeleteSetting(ctx, TokenKey); err != nil {
				return err
			}
		} else {
			value, _ := json.Marshal(token)
			if err := q.UpsertSetting(ctx, sqlc.UpsertSettingParams{Key: TokenKey, Value: value, UpdatedBy: &editor.ID}); err != nil {
				return err
			}
		}
		details, _ := json.Marshal(map[string]any{"fields": []string{TokenKey}})
		return q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: &editor.ID, Action: "settings", Details: details})
	})
}

// Update saves every field of next and audits the ones that changed.
func (s *Service) Update(ctx context.Context, editor auth.Editor, next Settings) (Response, error) {
	if err := next.Validate(); err != nil {
		return Response{}, err
	}
	current, err := s.Get(ctx)
	if err != nil {
		return Response{}, err
	}
	before, err := toFields(current.Settings)
	if err != nil {
		return Response{}, err
	}
	after, err := toFields(next)
	if err != nil {
		return Response{}, err
	}

	changed := []string{}
	for key, value := range after {
		if string(before[key]) != string(value) {
			changed = append(changed, key)
		}
	}
	slices.Sort(changed)

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		for _, key := range changed {
			if err := q.UpsertSetting(ctx, sqlc.UpsertSettingParams{Key: key, Value: after[key], UpdatedBy: &editor.ID}); err != nil {
				return err
			}
		}
		if len(changed) == 0 {
			return nil
		}
		details, err := json.Marshal(map[string]any{"fields": changed})
		if err != nil {
			return err
		}
		return q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: &editor.ID, Action: "settings", Details: details})
	})
	if err != nil {
		return Response{}, err
	}
	return s.Get(ctx)
}

// toFields splits settings into one JSON value per field name.
func toFields(s Settings) (map[string]json.RawMessage, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	return fields, json.Unmarshal(b, &fields)
}

// Register mounts the settings routes on r (editors only):
//
//	GET /admin/settings           → Response
//	PUT /admin/settings  Settings → Response
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	r.Handle(http.MethodGet, "/admin/settings", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		res, err := svc.Get(req.Context())
		httpx.Respond(w, req, logger, res, err)
	}))
	r.Handle(http.MethodPut, "/admin/settings", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		var body Settings
		if !httpx.DecodeJSON(w, req, &body) {
			return
		}
		res, err := svc.Update(req.Context(), auth.EditorFrom(req.Context()), body)
		httpx.Respond(w, req, logger, res, err)
	}))
	// PUT /admin/settings/telegram-token {token} → Response: saves ("" removes) the bot token
	r.Handle(http.MethodPut, "/admin/settings/telegram-token", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		if !httpx.DecodeJSON(w, req, &body) {
			return
		}
		if err := svc.SetTelegramToken(req.Context(), auth.EditorFrom(req.Context()), body.Token); err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		res, err := svc.Get(req.Context())
		httpx.Respond(w, req, logger, res, err)
	}))
}
