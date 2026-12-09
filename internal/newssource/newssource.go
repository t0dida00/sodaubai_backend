// Package newssource is the admin side of the news sites the
// AI searches for reputable articles about an incident: listing them, adding
// one, editing or pausing it. The groups the originals are crawled from
// (channels) are package channel.
package newssource

import (
	"context"
	"encoding/json"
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

// Source is a news site as shown in the admin list.
type Source struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Domain    string    `json:"domain"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"createdAt"`
	// Links is the number of verified links on this domain (or a subdomain).
	Links int `json:"links"`
}

// Input is a source as created or edited by an editor.
type Input struct {
	Name string `json:"name"`
	// Domain may be typed as a full address ("https://www.vnexpress.net/abc"):
	// it is reduced to the host without "www.".
	Domain string `json:"domain"`
	Active bool   `json:"active"`
}

var domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`)

// Domain reduces an address to its lower-case host without "www.":
// "https://www.VnExpress.net/thoi-su" → "vnexpress.net". It does not validate.
func Domain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(s, ".")
	return strings.TrimPrefix(s, "www.")
}

func (in *Input) normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Domain = Domain(in.Domain)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 {
		return httpx.Invalid("The name cannot be empty and can have at most 120 characters")
	}
	if len(in.Domain) > 253 || !domainRe.MatchString(in.Domain) {
		return httpx.Invalid("Invalid domain, e.g. vnexpress.net")
	}
	return nil
}

const (
	msgNotFound    = "News site not found"
	msgNameTaken   = "A news site with this name already exists"
	msgDomainTaken = "This domain is already in the list"
)

// Service manages news sources; every change is audited.
type Service struct {
	pool *pgxpool.Pool
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// List returns every source, active ones first.
func (s *Service) List(ctx context.Context) ([]Source, error) {
	rows, err := sqlc.New(s.pool).ListNewsSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Source, len(rows))
	for i, r := range rows {
		out[i] = Source{
			ID: r.ID, Name: r.Name, Domain: r.Domain, Active: r.Active,
			CreatedAt: post.InVietnam(r.CreatedAt), Links: int(r.LinkCount),
		}
	}
	return out, nil
}

// Create adds a source and returns its id.
func (s *Service) Create(ctx context.Context, editor auth.Editor, in Input) (int64, error) {
	if err := in.normalize(); err != nil {
		return 0, err
	}
	var id int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if err := checkTaken(ctx, q, 0, in); err != nil {
			return err
		}
		var err error
		if id, err = q.CreateNewsSource(ctx, sqlc.CreateNewsSourceParams{Name: in.Name, Domain: in.Domain, Active: in.Active}); err != nil {
			return err
		}
		return audit(ctx, q, editor, "news_source.create", map[string]any{"source": id, "domain": in.Domain})
	})
	return id, err
}

// Update replaces a source's fields.
func (s *Service) Update(ctx context.Context, editor auth.Editor, id int64, in Input) error {
	if err := in.normalize(); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		// Unknown id first, so a missing source is a 404 even when its new name is taken
		if exists, err := q.NewsSourceExists(ctx, id); err != nil {
			return err
		} else if !exists {
			return httpx.NotFound(msgNotFound)
		}
		if err := checkTaken(ctx, q, id, in); err != nil {
			return err
		}
		n, err := q.UpdateNewsSource(ctx, sqlc.UpdateNewsSourceParams{ID: id, Name: in.Name, Domain: in.Domain, Active: in.Active})
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.NotFound(msgNotFound)
		}
		return audit(ctx, q, editor, "news_source.update", map[string]any{"source": id, "active": in.Active})
	})
}

// checkTaken refuses a name or domain another source (not id) already has.
func checkTaken(ctx context.Context, q *sqlc.Queries, id int64, in Input) error {
	taken, err := q.NewsSourceNameTaken(ctx, sqlc.NewsSourceNameTakenParams{Name: in.Name, ID: id})
	if err != nil {
		return err
	}
	if taken {
		return httpx.Conflict(msgNameTaken)
	}
	if taken, err = q.NewsSourceDomainTaken(ctx, sqlc.NewsSourceDomainTakenParams{Domain: in.Domain, ID: id}); err != nil {
		return err
	}
	if taken {
		return httpx.Conflict(msgDomainTaken)
	}
	return nil
}

func audit(ctx context.Context, q *sqlc.Queries, editor auth.Editor, action string, details any) error {
	b, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: &editor.ID, Action: action, Details: b})
}

// Register mounts the news source routes on r (editors only):
//
//	GET  /admin/news-sources           → []Source
//	POST /admin/news-sources      Input → {id}
//	PUT  /admin/news-sources/{id} Input → {id}
//	POST /admin/news-sources/import {rows} → ImportResult
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	protect := func(fn http.HandlerFunc) http.HandlerFunc { return authSvc.Require(logger, fn) }
	registerImport(r, svc, protect, func(w http.ResponseWriter, req *http.Request, v any, err error) {
		httpx.Respond(w, req, logger, v, err)
	})

	r.Handle(http.MethodGet, "/admin/news-sources", protect(func(w http.ResponseWriter, req *http.Request) {
		list, err := svc.List(req.Context())
		httpx.Respond(w, req, logger, list, err)
	}))
	r.Handle(http.MethodPost, "/admin/news-sources", protect(func(w http.ResponseWriter, req *http.Request) {
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		id, err := svc.Create(req.Context(), auth.EditorFrom(req.Context()), in)
		httpx.Respond(w, req, logger, map[string]int64{"id": id}, err)
	}))
	r.Handle(http.MethodPut, "/admin/news-sources/{id}", protect(func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(req.PathValue("id"), 10, 64)
		if err != nil {
			httpx.Error(w, http.StatusNotFound, msgNotFound)
			return
		}
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		err = svc.Update(req.Context(), auth.EditorFrom(req.Context()), id, in)
		httpx.Respond(w, req, logger, map[string]int64{"id": id}, err)
	}))
}
