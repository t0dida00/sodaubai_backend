// Package topic holds the list of topics a post can belong to: the ones built
// into the code and the ones an editor added themselves.
package topic

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"log/slog"
	"net/http"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/textmatch"
)

// MaxLabelRunes is the longest a topic's name may be. A topic is a chip in the
// admin and on the public site, not a sentence.
const MaxLabelRunes = 40

// Topic is a value as it is stored on a post, with the Vietnamese name shown
// for it.
type Topic struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Service reads and adds the topics editors have made.
type Service struct{ pool *pgxpool.Pool }

func NewService(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// Values returns every topic value a post may carry: the built-in ones first,
// in their display order, then the ones editors added.
func (s *Service) Values(ctx context.Context) ([]string, error) {
	values := make([]string, 0, len(post.Categories)+8)
	values = append(values, post.Categories...)
	rows, err := sqlc.New(s.pool).ListCustomTopics(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		values = append(values, r.Value)
	}
	return values, nil
}

// Custom returns only the topics editors added, in the order they were made.
func (s *Service) Custom(ctx context.Context) ([]Topic, error) {
	rows, err := sqlc.New(s.pool).ListCustomTopics(ctx)
	if err != nil {
		return nil, err
	}
	topics := make([]Topic, 0, len(rows))
	for _, r := range rows {
		topics = append(topics, Topic{Value: r.Value, Label: r.Label})
	}
	return topics, nil
}

// Add stores a topic under the name an editor typed and returns it. A name
// already in use — whatever its case or spacing, and whether it is built in or
// added before — gives back the topic that holds it, so the same words never
// become two topics. editor is kept only to say who made it.
func (s *Service) Add(ctx context.Context, label, editor string) (Topic, error) {
	label = strings.Join(strings.Fields(label), " ")
	if label == "" {
		return Topic{}, httpx.Invalid("Type a name for the topic")
	}
	if utf8.RuneCountInString(label) > MaxLabelRunes {
		return Topic{}, httpx.Invalid("A topic's name can have at most %d characters", MaxLabelRunes)
	}
	value := Slug(label)
	if value == "" {
		return Topic{}, httpx.Invalid("A topic's name must have letters or digits in it")
	}

	q := sqlc.New(s.pool)
	// A name already taken by one of the built-in topics gives that one back.
	if v, ok := builtInByLabel(label); ok {
		return Topic{Value: v, Label: label}, nil
	}
	row, err := q.CreateCustomTopic(ctx, sqlc.CreateCustomTopicParams{Value: value, Label: label, CreatedBy: editor})
	if err == nil {
		return Topic{Value: row.Value, Label: row.Label}, nil
	}
	// The unique index on the folded label: the same name, written differently.
	existing, getErr := q.GetCustomTopicByLabel(ctx, label)
	if getErr == nil {
		return Topic{Value: existing.Value, Label: existing.Label}, nil
	}
	if !errors.Is(getErr, pgx.ErrNoRows) {
		return Topic{}, getErr
	}
	return Topic{}, fmt.Errorf("add topic: %w", err)
}

// builtInByLabel finds a built-in topic whose value matches the slug of label,
// so "Lừa đảo" typed by hand is recognised as the built-in "lua-dao".
func builtInByLabel(label string) (string, bool) {
	slug := Slug(label)
	for _, c := range post.Categories {
		if c == slug {
			return c, true
		}
	}
	return "", false
}

// Slug turns a Vietnamese name into the value stored on a post: lowercase,
// without diacritics, words joined by "-" ("Hàng giả" → "hang-gia"). It is how
// the built-in values were written, so a name matching one of them lands on it.
func Slug(label string) string {
	var b strings.Builder
	dash := false
	for _, r := range textmatch.Fold(label) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	return b.String()
}

// Register mounts the topic routes on r (editors only):
//
//	GET  /admin/topics            → []Topic (the ones editors added)
//	POST /admin/topics {label}    → Topic   (adds one, or gives back the one holding that name)
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	protect := func(fn http.HandlerFunc) http.HandlerFunc { return authSvc.Require(logger, fn) }

	r.Handle(http.MethodGet, "/admin/topics", protect(func(w http.ResponseWriter, req *http.Request) {
		list, err := svc.Custom(req.Context())
		httpx.Respond(w, req, logger, list, err)
	}))
	r.Handle(http.MethodPost, "/admin/topics", protect(func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Label string `json:"label"`
		}
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		t, err := svc.Add(req.Context(), in.Label, auth.EditorFrom(req.Context()).Name)
		httpx.Respond(w, req, logger, t, err)
	}))
}
