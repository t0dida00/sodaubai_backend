package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/csvx"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
)

// MaxImport is the most accounts one CSV import may add.
const MaxImport = 200

// ExportColumns are the columns of the accounts' CSV file, named and ordered
// like the admin's table. An import reads Account, Bot name and Secret and
// ignores the others, so an exported file can be edited and imported elsewhere.
var ExportColumns = []string{"Account", "Bot name", "Status", "Status message", "Secret", "Last used", "Last updated"}

// ImportRow is one account of an import (a line of the CSV, read by the
// admin); Line is its line in the file, for the messages.
type ImportRow struct {
	Line      int    `json:"line"`
	Label     string `json:"label"`
	Account   string `json:"account"`
	SecretRef string `json:"secretRef"`
}

// RowError is why a line of an import was refused.
type RowError struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// ImportResult is the outcome of an import: either every account was created
// (Created), or none was and Errors says why, line by line.
type ImportResult struct {
	Created int        `json:"created"`
	Errors  []RowError `json:"errors"`
}

// Import adds accounts in bulk, all or nothing: every line is checked first
// (the rules of an account added by hand: a name used once in the file and not
// taken yet, an account that is only a name or link, a secret's name, never a
// credential), and nothing is created while any line is wrong. New accounts
// start paused, as when added by hand; each is audited.
func (s *Service) Import(ctx context.Context, editor auth.Editor, rows []ImportRow) (ImportResult, error) {
	if len(rows) == 0 {
		return ImportResult{}, httpx.Invalid("The file has no accounts")
	}
	if len(rows) > MaxImport {
		return ImportResult{}, httpx.Invalid("At most %d accounts can be imported at once", MaxImport)
	}
	result := ImportResult{Errors: []RowError{}}
	err := s.inTx(ctx, func(q *sqlc.Queries) error {
		inputs := make([]Input, len(rows))
		seen := map[string]int{}
		for i, r := range rows {
			fail := func(msg string) { result.Errors = append(result.Errors, RowError{Line: r.Line, Message: msg}) }
			in := Input{Label: r.Label, Account: r.Account, SecretRef: r.SecretRef}
			if err := in.normalize(true); err != nil {
				fail(problemMessage(err))
				continue
			}
			key := strings.ToLower(in.Label)
			if first, dup := seen[key]; dup {
				fail(fmt.Sprintf("The name “%s” is already on line %d", in.Label, first))
				continue
			}
			seen[key] = r.Line
			if err := labelFree(ctx, q, in.Label, 0); err != nil {
				if !isProblem(err) {
					return err
				}
				fail(problemMessage(err))
				continue
			}
			inputs[i] = in
		}
		if len(result.Errors) > 0 {
			return nil
		}
		for _, in := range inputs {
			id, err := q.CreateBot(ctx, sqlc.CreateBotParams{Label: in.Label, Platform: "facebook", SecretRef: in.SecretRef, Account: in.Account})
			if err != nil {
				return err
			}
			if err := audit(ctx, q, editor, "bot.create", map[string]any{"bot": id, "via": "import"}); err != nil {
				return err
			}
			result.Created++
		}
		return nil
	})
	return result, err
}

// ExportRecords turns accounts into CSV rows (ExportColumns), times in Vietnam time.
func ExportRecords(list []Account) [][]string {
	out := make([][]string, len(list))
	for i, a := range list {
		var message, lastUsed string
		if a.StatusMessage != nil {
			message = *a.StatusMessage
		}
		if a.LastUsedAt != nil {
			lastUsed = a.LastUsedAt.Format(time.RFC3339)
		}
		out[i] = []string{a.Account, a.Label, a.Status, message, a.SecretRef, lastUsed, a.UpdatedAt.Format(time.RFC3339)}
	}
	return out
}

func isProblem(err error) bool {
	var p *httpx.Problem
	return errors.As(err, &p)
}

// problemMessage is the message of a validation problem, or a general one.
func problemMessage(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Message
	}
	return "This line is not valid"
}

// GET  /admin/bots/export         → CSV file (ExportColumns)
// POST /admin/bots/import {rows}  → ImportResult (200 even when lines are refused: then nothing was created)
func registerCSV(r *httpx.Router, svc *Service, protect func(http.HandlerFunc) http.HandlerFunc, logger *slog.Logger, now func() time.Time) {
	r.Handle(http.MethodGet, "/admin/bots/export", protect(func(w http.ResponseWriter, req *http.Request) {
		list, err := svc.List(req.Context())
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		csvx.Write(w, req, logger, csvx.FileName("BotAccounts", post.InVietnam(now())), ExportColumns, ExportRecords(list))
	}))
	r.Handle(http.MethodPost, "/admin/bots/import", protect(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Rows []ImportRow `json:"rows"`
		}
		if !httpx.DecodeJSON(w, req, &body) {
			return
		}
		result, err := svc.Import(req.Context(), auth.EditorFrom(req.Context()), body.Rows)
		httpx.Respond(w, req, logger, result, err)
	}))
}
