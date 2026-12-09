// Package bot manages the social network accounts the crawler logs in with.
//
// Credentials never enter the database: an account only names the secret that
// holds its session on the crawler host (SecretRef). Editors can pause or
// activate an account; the crawler marks it "checkpoint" or "error" when the
// platform blocks it, and then stops using it until an editor has dealt with
// it. The crawler must not switch to another account to get around a block.
package bot

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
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
)

// Statuses. Editors may only set active or paused.
const (
	StatusActive     = "active"
	StatusPaused     = "paused"
	StatusCheckpoint = "checkpoint"
	StatusError      = "error"
)

// Account is a crawler account as shown in the admin list.
type Account struct {
	ID int64 `json:"id"`
	// Label is the bot's own name in the admin ("Bot Sài Gòn 1").
	Label string `json:"label"`
	// Account is the account's name or profile link on the platform, "" if not
	// filled in. Only there for people to recognise it; never a credential.
	Account  string `json:"account"`
	Platform string `json:"platform"`
	// SecretRef names the secret holding the session on the crawler host.
	SecretRef       string     `json:"secretRef"`
	Status          string     `json:"status"`
	StatusMessage   *string    `json:"statusMessage"`
	StatusChangedAt time.Time  `json:"statusChangedAt"`
	LastUsedAt      *time.Time `json:"lastUsedAt"`
	CreatedAt       time.Time  `json:"createdAt"`
	// UpdatedAt is the last change by an editor or by the crawler.
	UpdatedAt time.Time `json:"updatedAt"`
}

// Input is an account as created or edited by an editor. Status is ignored on
// create (a new account starts paused, until its secret is in place).
type Input struct {
	Label     string `json:"label"`
	Account   string `json:"account"`
	SecretRef string `json:"secretRef"`
	Status    string `json:"status"`
}

var secretRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,119}$`)

func (in *Input) normalize(create bool) error {
	in.Label = strings.TrimSpace(in.Label)
	in.SecretRef = strings.TrimSpace(in.SecretRef)
	in.Account = strings.TrimSpace(in.Account)
	if in.Label == "" || utf8.RuneCountInString(in.Label) > 80 {
		return httpx.Invalid("The bot name cannot be empty and can have at most 80 characters")
	}
	// Optional. A name, an email or a profile link has no spaces or ";": a
	// pasted cookie or "user / password" pair does, so it is refused
	if utf8.RuneCountInString(in.Account) > 120 || strings.ContainsAny(in.Account, "; \t\r\n") {
		return httpx.Invalid("The account is only a name or a profile link (at most 120 characters, no spaces); never paste a cookie or a password")
	}
	// A pasted cookie or password would contain "=", ";", spaces…: refuse it
	if !secretRef.MatchString(in.SecretRef) {
		return httpx.Invalid("Enter only the secret's name on the crawler machine (letters, digits, . _ - /); never paste a cookie or a password")
	}
	if create {
		in.Status = StatusPaused
	} else if in.Status != StatusActive && in.Status != StatusPaused {
		return httpx.Invalid("An account can only be activated or paused")
	}
	return nil
}

const (
	msgNotFound   = "Account not found"
	msgLabelTaken = "A bot with this name already exists"
)

// Service manages crawler accounts; every change is audited.
type Service struct {
	pool *pgxpool.Pool
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// List returns every account, those needing attention first.
func (s *Service) List(ctx context.Context) ([]Account, error) {
	rows, err := sqlc.New(s.pool).ListBots(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Account, len(rows))
	for i, r := range rows {
		out[i] = toAccount(r)
	}
	return out, nil
}

// Create adds a paused account.
func (s *Service) Create(ctx context.Context, editor auth.Editor, in Input) (Account, error) {
	if err := in.normalize(true); err != nil {
		return Account{}, err
	}
	var id int64
	err := s.inTx(ctx, func(q *sqlc.Queries) error {
		if err := labelFree(ctx, q, in.Label, 0); err != nil {
			return err
		}
		var err error
		if id, err = q.CreateBot(ctx, sqlc.CreateBotParams{Label: in.Label, Platform: "facebook", SecretRef: in.SecretRef, Account: in.Account}); err != nil {
			return err
		}
		return audit(ctx, q, editor, "bot.create", map[string]any{"bot": id})
	})
	if err != nil {
		return Account{}, err
	}
	return s.get(ctx, id)
}

// Update replaces an account's bot name, account name, secret name and status.
func (s *Service) Update(ctx context.Context, editor auth.Editor, id int64, in Input) (Account, error) {
	if err := in.normalize(false); err != nil {
		return Account{}, err
	}
	err := s.inTx(ctx, func(q *sqlc.Queries) error {
		if err := labelFree(ctx, q, in.Label, id); err != nil {
			return err
		}
		n, err := q.UpdateBot(ctx, sqlc.UpdateBotParams{ID: id, Label: in.Label, SecretRef: in.SecretRef, Account: in.Account, Status: sqlc.BotStatus(in.Status)})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.NotFound(msgNotFound)
		}
		return audit(ctx, q, editor, "bot.update", map[string]any{"bot": id, "status": in.Status, "secretRef": in.SecretRef})
	})
	if err != nil {
		return Account{}, err
	}
	return s.get(ctx, id)
}

// StatusCounts returns how many accounts are in each status.
func (s *Service) StatusCounts(ctx context.Context) (map[string]int, error) {
	rows, err := sqlc.New(s.pool).CountBotsByStatus(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{StatusActive: 0, StatusPaused: 0, StatusCheckpoint: 0, StatusError: 0}
	for _, r := range rows {
		counts[string(r.Status)] = int(r.Count)
	}
	return counts, nil
}

func (s *Service) get(ctx context.Context, id int64) (Account, error) {
	r, err := sqlc.New(s.pool).GetBot(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, httpx.NotFound(msgNotFound)
	}
	return toAccount(r), err
}

func (s *Service) inTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

func labelFree(ctx context.Context, q *sqlc.Queries, label string, id int64) error {
	taken, err := q.BotLabelTaken(ctx, sqlc.BotLabelTakenParams{Label: label, ID: id})
	if err == nil && taken {
		return httpx.Conflict(msgLabelTaken)
	}
	return err
}

func toAccount(r sqlc.BotAccount) Account {
	a := Account{
		ID: r.ID, Label: r.Label, Account: r.Account, Platform: r.Platform, SecretRef: r.SecretRef, Status: string(r.Status),
		StatusMessage: r.StatusMessage, StatusChangedAt: post.InVietnam(r.StatusChangedAt), CreatedAt: post.InVietnam(r.CreatedAt),
		UpdatedAt: post.InVietnam(r.UpdatedAt),
	}
	if r.LastUsedAt != nil {
		t := post.InVietnam(*r.LastUsedAt)
		a.LastUsedAt = &t
	}
	return a
}

func audit(ctx context.Context, q *sqlc.Queries, editor auth.Editor, action string, details any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: &editor.ID, Action: action, Details: b})
}

// Register mounts the account routes on r (editors only):
//
//	GET  /admin/bots           → []Account
//	POST /admin/bots      Input → Account
//	PUT  /admin/bots/{id} Input → Account
//
// and the CSV export and import (csv.go).
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	protect := func(fn http.HandlerFunc) http.HandlerFunc { return authSvc.Require(logger, fn) }
	registerCSV(r, svc, protect, logger, time.Now)

	r.Handle(http.MethodGet, "/admin/bots", protect(func(w http.ResponseWriter, req *http.Request) {
		list, err := svc.List(req.Context())
		httpx.Respond(w, req, logger, list, err)
	}))
	r.Handle(http.MethodPost, "/admin/bots", protect(func(w http.ResponseWriter, req *http.Request) {
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		a, err := svc.Create(req.Context(), auth.EditorFrom(req.Context()), in)
		httpx.Respond(w, req, logger, a, err)
	}))
	r.Handle(http.MethodPut, "/admin/bots/{id}", protect(func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(req.PathValue("id"), 10, 64)
		if err != nil {
			httpx.Error(w, http.StatusNotFound, msgNotFound)
			return
		}
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		a, err := svc.Update(req.Context(), auth.EditorFrom(req.Context()), id, in)
		httpx.Respond(w, req, logger, a, err)
	}))
}
