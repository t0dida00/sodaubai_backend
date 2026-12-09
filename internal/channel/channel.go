// Package channel is the admin side of the tracked groups (channels):
// listing them with their post counts, adding one, editing or pausing it.
// The public list of groups is served by package group.
package channel

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/textmatch"
)

// Channel is a tracked group as shown in the admin list.
type Channel struct {
	ID         string  `json:"id"`
	Platform   string  `json:"platform"`
	ExternalID *string `json:"externalId"`
	Name       string  `json:"name"`
	URL        string  `json:"url"`
	Logo       *string `json:"logo"`
	// FallbackLogo is our own copy of the avatar, used when Logo's address stops working.
	FallbackLogo         string     `json:"fallbackLogo,omitempty"`
	Members              int        `json:"members"`
	Active               bool       `json:"active"`
	CrawlIntervalMinutes int        `json:"crawlIntervalMinutes"`
	LastCrawledAt        *time.Time `json:"lastCrawledAt"`
	// CrawlState is "running" while the crawler reads the channel, "queued"
	// while a crawl an editor asked for waits its turn, nil otherwise.
	CrawlState *string `json:"crawlState"`
	// LastCrawl is the outcome of the most recent finished crawl; nil if none.
	LastCrawl *Crawl    `json:"lastCrawl"`
	CreatedAt time.Time `json:"createdAt"`
	Posts     Counts    `json:"posts"`
	// Bot is the crawler account that reads this channel; nil when none is assigned.
	Bot *Bot `json:"bot"`
}

// Crawl is the outcome of one crawl of a channel.
type Crawl struct {
	// Status is "succeeded" or "failed".
	Status string `json:"status"`
	// New is the number of posts stored as drafts.
	New int `json:"new"`
	// Message says why a crawl failed; nil when it succeeded.
	Message    *string   `json:"message"`
	FinishedAt time.Time `json:"finishedAt"`
}

// staleRun: a run still marked as running after this long was cut short
// (the crawler stopped mid-crawl) and is not shown as in progress.
const staleRun = 10 * time.Minute

// Bot is the crawler account assigned to a channel.
type Bot struct {
	ID     int64  `json:"id"`
	Label  string `json:"label"`
	Status string `json:"status"`
}

// Counts are a channel's posts: awaiting review, published, and all states.
type Counts struct {
	Draft     int `json:"draft"`
	Published int `json:"published"`
	Total     int `json:"total"`
}

// Input is a channel as created or edited by an editor. Active is ignored on
// create (a new channel starts active).
type Input struct {
	Name string `json:"name"`
	// URL is the channel's page; optional, "" when there is none.
	URL                  string `json:"url"`
	ExternalID           string `json:"externalId"`
	Members              int    `json:"members"`
	CrawlIntervalMinutes int    `json:"crawlIntervalMinutes"`
	Active               bool   `json:"active"`
	// BotID is the crawler account that reads the channel; nil for none.
	BotID *int64 `json:"botId"`
}

func (in *Input) normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	in.URL = strings.TrimSpace(in.URL)
	in.ExternalID = strings.TrimSpace(in.ExternalID)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 {
		return httpx.Invalid("The channel name cannot be empty and can have at most 120 characters")
	}
	// The link is optional (a channel may have no public page); "" means none
	if in.URL != "" {
		u, err := url.Parse(in.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return httpx.Invalid("The channel address must start with http:// or https://")
		}
	}
	if utf8.RuneCountInString(in.ExternalID) > 100 {
		return httpx.Invalid("The group ID can have at most 100 characters")
	}
	if in.Members < 0 {
		return httpx.Invalid("The member count cannot be negative")
	}
	if in.CrawlIntervalMinutes < 15 || in.CrawlIntervalMinutes > 1440 {
		return httpx.Invalid("The crawl interval must be between 15 and 1440 minutes")
	}
	return nil
}

const (
	msgNotFound  = "Channel not found"
	msgNameTaken = "A channel with this name already exists"
	msgNoBot     = "The bot account does not exist"
)

// Service manages channels; every change is audited.
type Service struct {
	pool *pgxpool.Pool
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// List returns every channel, active ones first.
func (s *Service) List(ctx context.Context) ([]Channel, error) {
	rows, err := sqlc.New(s.pool).ListChannels(ctx)
	if err != nil {
		return nil, err
	}
	runRows, err := sqlc.New(s.pool).ListLatestCrawlRuns(ctx)
	if err != nil {
		return nil, err
	}
	runs := make(map[string]sqlc.ListLatestCrawlRunsRow, len(runRows))
	for _, r := range runRows {
		runs[r.GroupID] = r
	}
	out := make([]Channel, len(rows))
	for i, r := range rows {
		var last *time.Time
		if r.LastCrawledAt != nil {
			t := post.InVietnam(*r.LastCrawledAt)
			last = &t
		}
		out[i] = Channel{
			ID: r.ID, Platform: r.Platform, ExternalID: r.ExternalID, Name: r.Name, URL: r.Url, Logo: r.Logo, FallbackLogo: post.StoredURL(r.LogoStoredKey),
			Members: int(r.Members), Active: r.Active, CrawlIntervalMinutes: int(r.CrawlIntervalMinutes),
			LastCrawledAt: last, CreatedAt: post.InVietnam(r.CreatedAt),
			Posts: Counts{Draft: int(r.DraftCount), Published: int(r.PublishedCount), Total: int(r.PostCount)},
		}
		run, hasRun := runs[r.ID]
		switch {
		case hasRun && run.Status == "running" && time.Since(run.StartedAt) < staleRun:
			out[i].CrawlState = new("running")
		case r.CrawlRequested:
			out[i].CrawlState = new("queued")
		}
		if hasRun && run.FinishedAt != nil && run.Status != "running" {
			out[i].LastCrawl = &Crawl{Status: run.Status, New: int(run.Items), Message: run.Message, FinishedAt: post.InVietnam(*run.FinishedAt)}
		}
		if r.BotID != nil && r.BotLabel != nil && r.BotStatus != nil {
			out[i].Bot = &Bot{ID: *r.BotID, Label: *r.BotLabel, Status: string(*r.BotStatus)}
		}
	}
	return out, nil
}

// Create adds an active channel; its id is a slug of the name.
func (s *Service) Create(ctx context.Context, editor auth.Editor, in Input) (string, error) {
	if err := in.normalize(); err != nil {
		return "", err
	}
	var id string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		taken, err := q.ChannelNameTaken(ctx, sqlc.ChannelNameTakenParams{Name: in.Name, ID: ""})
		if err != nil {
			return err
		}
		if taken {
			return httpx.Conflict(msgNameTaken)
		}
		if err := botKnown(ctx, q, in.BotID); err != nil {
			return err
		}
		if id, err = freeID(ctx, q, Slug(in.Name)); err != nil {
			return err
		}
		if err := q.CreateChannel(ctx, sqlc.CreateChannelParams{
			ID: id, ExternalID: optional(in.ExternalID), Name: in.Name, Url: in.URL,
			Members: int32(in.Members), CrawlIntervalMinutes: int32(in.CrawlIntervalMinutes), BotAccountID: in.BotID,
		}); err != nil {
			return err
		}
		return audit(ctx, q, editor, "channel.create", map[string]string{"channel": id})
	})
	return id, err
}

// Update replaces a channel's editable fields.
func (s *Service) Update(ctx context.Context, editor auth.Editor, id string, in Input) error {
	if err := in.normalize(); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		// Unknown id first, so a missing channel is a 404 even when its new name is taken
		if _, err := q.GroupName(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return httpx.NotFound(msgNotFound)
		} else if err != nil {
			return err
		}
		taken, err := q.ChannelNameTaken(ctx, sqlc.ChannelNameTakenParams{Name: in.Name, ID: id})
		if err != nil {
			return err
		}
		if taken {
			return httpx.Conflict(msgNameTaken)
		}
		if err := botKnown(ctx, q, in.BotID); err != nil {
			return err
		}
		n, err := q.UpdateChannel(ctx, sqlc.UpdateChannelParams{
			ID: id, ExternalID: optional(in.ExternalID), Name: in.Name, Url: in.URL, Members: int32(in.Members),
			Active: in.Active, CrawlIntervalMinutes: int32(in.CrawlIntervalMinutes), BotAccountID: in.BotID,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.NotFound(msgNotFound)
		}
		return audit(ctx, q, editor, "channel.update", map[string]any{"channel": id, "active": in.Active, "url": in.URL, "bot": in.BotID})
	})
}

// botKnown refuses an assignment to an account that does not exist.
func botKnown(ctx context.Context, q *sqlc.Queries, id *int64) error {
	if id == nil {
		return nil
	}
	exists, err := q.BotExists(ctx, *id)
	if err == nil && !exists {
		return httpx.Invalid(msgNoBot)
	}
	return err
}

// Slug turns a name into an id: "Review Sài Gòn" → "review-sai-gon".
func Slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range textmatch.Normalize(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if b.Len() > 0 && !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	slug := strings.TrimSuffix(b.String(), "-")
	if len(slug) > 60 {
		slug = strings.TrimSuffix(slug[:60], "-")
	}
	if slug == "" {
		return "kenh"
	}
	return slug
}

// freeID returns base, or base-2, base-3… if taken.
func freeID(ctx context.Context, q *sqlc.Queries, base string) (string, error) {
	id := base
	for n := 2; ; n++ {
		exists, err := q.ChannelExists(ctx, sqlc.ChannelExistsParams{ID: id, Name: ""})
		if err != nil || !exists {
			return id, err
		}
		id = base + "-" + strconv.Itoa(n)
	}
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func audit(ctx context.Context, q *sqlc.Queries, editor auth.Editor, action string, details any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: &editor.ID, Action: action, Details: b})
}

// Register mounts the channel routes on r (editors only):
//
//	GET  /admin/channels           → []Channel
//	POST /admin/channels      Input → {id}
//	PUT  /admin/channels/{id} Input → {id}
//	POST /admin/channels/import {rows} → ImportResult
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	protect := func(fn http.HandlerFunc) http.HandlerFunc { return authSvc.Require(logger, fn) }
	registerImport(r, svc, protect, func(w http.ResponseWriter, req *http.Request, v any, err error) {
		httpx.Respond(w, req, logger, v, err)
	})

	r.Handle(http.MethodGet, "/admin/channels", protect(func(w http.ResponseWriter, req *http.Request) {
		list, err := svc.List(req.Context())
		httpx.Respond(w, req, logger, list, err)
	}))
	r.Handle(http.MethodPost, "/admin/channels", protect(func(w http.ResponseWriter, req *http.Request) {
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		id, err := svc.Create(req.Context(), auth.EditorFrom(req.Context()), in)
		httpx.Respond(w, req, logger, map[string]string{"id": id}, err)
	}))
	r.Handle(http.MethodPut, "/admin/channels/{id}", protect(func(w http.ResponseWriter, req *http.Request) {
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		id := req.PathValue("id")
		err := svc.Update(req.Context(), auth.EditorFrom(req.Context()), id, in)
		httpx.Respond(w, req, logger, map[string]string{"id": id}, err)
	}))
}
