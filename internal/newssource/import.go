package newssource

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
)

// MaxImport is the most news sites one CSV import may add.
const MaxImport = 500

// ImportRow is one news site of an import (a line of the CSV, read by the
// admin): Line is its line in the file, for the messages.
type ImportRow struct {
	Line   int    `json:"line"`
	Name   string `json:"name"`
	Domain string `json:"domain"`
	Active bool   `json:"active"`
}

// RowError is why a line of an import was refused.
type RowError struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// ImportResult is the outcome of an import: either every news site was
// created (Created), or none was and Errors says why, line by line.
type ImportResult struct {
	Created int        `json:"created"`
	Errors  []RowError `json:"errors"`
}

// Import adds news sites in bulk, all or nothing: every line is checked first
// (the same rules as a site added by hand, a name and a domain used once in
// the file and not taken yet), and nothing is created while any line is
// wrong. Each new site is audited.
func (s *Service) Import(ctx context.Context, editor auth.Editor, rows []ImportRow) (ImportResult, error) {
	if len(rows) == 0 {
		return ImportResult{}, httpx.Invalid("The file has no news sites")
	}
	if len(rows) > MaxImport {
		return ImportResult{}, httpx.Invalid("At most %d news sites can be imported at once", MaxImport)
	}
	result := ImportResult{Errors: []RowError{}}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		inputs := make([]Input, len(rows))
		names, domains := map[string]int{}, map[string]int{}
		for i, r := range rows {
			in := Input{Name: r.Name, Domain: r.Domain, Active: r.Active}
			fail := func(msg string) { result.Errors = append(result.Errors, RowError{Line: r.Line, Message: msg}) }
			if err := in.normalize(); err != nil {
				fail(problemMessage(err))
				continue
			}
			if first, dup := names[strings.ToLower(in.Name)]; dup {
				fail(fmt.Sprintf("The name “%s” is already on line %d", in.Name, first))
				continue
			}
			if first, dup := domains[in.Domain]; dup {
				fail(fmt.Sprintf("The domain %s is already on line %d", in.Domain, first))
				continue
			}
			names[strings.ToLower(in.Name)], domains[in.Domain] = r.Line, r.Line
			if err := checkTaken(ctx, q, 0, in); err != nil {
				var p *httpx.Problem
				if !errors.As(err, &p) {
					return err
				}
				fail(p.Message)
				continue
			}
			inputs[i] = in
		}
		if len(result.Errors) > 0 {
			return nil
		}
		for _, in := range inputs {
			id, err := q.CreateNewsSource(ctx, sqlc.CreateNewsSourceParams{Name: in.Name, Domain: in.Domain, Active: in.Active})
			if err != nil {
				return err
			}
			if err := audit(ctx, q, editor, "news_source.create", map[string]any{"source": id, "domain": in.Domain, "via": "import"}); err != nil {
				return err
			}
			result.Created++
		}
		return nil
	})
	return result, err
}

// problemMessage is the message of a validation problem, or a general one.
func problemMessage(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Message
	}
	return "This line is not valid"
}

// registerImport mounts POST /admin/news-sources/import {rows} → ImportResult
// (200 even when lines are refused: then nothing was created).
func registerImport(r *httpx.Router, svc *Service, protect func(http.HandlerFunc) http.HandlerFunc, respond func(http.ResponseWriter, *http.Request, any, error)) {
	r.Handle(http.MethodPost, "/admin/news-sources/import", protect(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Rows []ImportRow `json:"rows"`
		}
		if !httpx.DecodeJSON(w, req, &body) {
			return
		}
		result, err := svc.Import(req.Context(), auth.EditorFrom(req.Context()), body.Rows)
		respond(w, req, result, err)
	}))
}
