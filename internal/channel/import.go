package channel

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

// MaxImport is the most channels one CSV import may add.
const MaxImport = 500

// ImportRow is one channel of an import (a line of the CSV, read by the
// admin): Line is its line in the file, for the messages; Bot is the crawler
// account's name ("" for none).
type ImportRow struct {
	Line                 int    `json:"line"`
	Name                 string `json:"name"`
	URL                  string `json:"url"`
	ExternalID           string `json:"externalId"`
	Members              int    `json:"members"`
	CrawlIntervalMinutes int    `json:"crawlIntervalMinutes"`
	Bot                  string `json:"bot"`
}

// RowError is why a line of an import was refused.
type RowError struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// ImportResult is the outcome of an import: either every channel was created
// (Created), or none was and Errors says why, line by line.
type ImportResult struct {
	Created int        `json:"created"`
	Errors  []RowError `json:"errors"`
}

// DefaultInterval is the crawl interval of an imported channel that gives
// none, in minutes: the same two hours as the column's default.
const DefaultInterval = 120

// Import adds channels in bulk, all or nothing: every line is checked first
// (the same rules as a channel added by hand, a name used once in the file
// and not taken yet, a known bot), and nothing is created while any line is
// wrong. New channels start active, as when added by hand; each is audited.
func (s *Service) Import(ctx context.Context, editor auth.Editor, rows []ImportRow) (ImportResult, error) {
	if len(rows) == 0 {
		return ImportResult{}, httpx.Invalid("The file has no channels")
	}
	if len(rows) > MaxImport {
		return ImportResult{}, httpx.Invalid("At most %d channels can be imported at once", MaxImport)
	}
	result := ImportResult{Errors: []RowError{}}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		bots, err := q.BotIDsByLabel(ctx)
		if err != nil {
			return err
		}
		botID := map[string]int64{}
		for _, b := range bots {
			botID[strings.ToLower(strings.TrimSpace(b.Label))] = b.ID
		}
		inputs := make([]Input, len(rows))
		seen := map[string]int{}
		for i, r := range rows {
			in := Input{Name: r.Name, URL: r.URL, ExternalID: r.ExternalID, Members: r.Members, CrawlIntervalMinutes: r.CrawlIntervalMinutes, Active: true}
			if in.CrawlIntervalMinutes == 0 {
				in.CrawlIntervalMinutes = DefaultInterval
			}
			fail := func(msg string) { result.Errors = append(result.Errors, RowError{Line: r.Line, Message: msg}) }
			if err := in.normalize(); err != nil {
				fail(problemMessage(err))
				continue
			}
			if bot := strings.ToLower(strings.TrimSpace(r.Bot)); bot != "" {
				id, ok := botID[bot]
				if !ok {
					fail(fmt.Sprintf("No bot account is named “%s”", strings.TrimSpace(r.Bot)))
					continue
				}
				in.BotID = &id
			}
			key := strings.ToLower(in.Name)
			if first, dup := seen[key]; dup {
				fail(fmt.Sprintf("The name “%s” is already on line %d", in.Name, first))
				continue
			}
			seen[key] = r.Line
			taken, err := q.ChannelNameTaken(ctx, sqlc.ChannelNameTakenParams{Name: in.Name, ID: ""})
			if err != nil {
				return err
			}
			if taken {
				fail(msgNameTaken)
				continue
			}
			inputs[i] = in
		}
		if len(result.Errors) > 0 {
			return nil
		}
		for _, in := range inputs {
			id, err := freeID(ctx, q, Slug(in.Name))
			if err != nil {
				return err
			}
			if err := q.CreateChannel(ctx, sqlc.CreateChannelParams{
				ID: id, ExternalID: optional(in.ExternalID), Name: in.Name, Url: in.URL,
				Members: int32(in.Members), CrawlIntervalMinutes: int32(in.CrawlIntervalMinutes), BotAccountID: in.BotID,
			}); err != nil {
				return err
			}
			if err := audit(ctx, q, editor, "channel.create", map[string]string{"channel": id, "via": "import"}); err != nil {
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

func registerImport(r *httpx.Router, svc *Service, protect func(http.HandlerFunc) http.HandlerFunc, respond func(http.ResponseWriter, *http.Request, any, error)) {
	// POST /admin/channels/import {rows} → ImportResult (200 even when lines are refused: then nothing was created)
	r.Handle(http.MethodPost, "/admin/channels/import", protect(func(w http.ResponseWriter, req *http.Request) {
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
