// Package classifier judges whether a crawled post is what the site is about:
// drama (a controversy, accusation, scam…) or breaking news. It asks an AI
// decision model (Jev, by TypeSafe) two yes/no questions about the post's
// text and stores the outcome in posts.relevance: "relevant", "irrelevant",
// or "unknown" when the model is not sure. It only labels: editors still
// decide what is published.
//
// Only the post's text is sent to the model; never its media, its address,
// its group or anything about who posted it. No probability is stored.
package classifier

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/setting"
)

// Relevance values (posts.relevance).
const (
	Relevant   = "relevant"
	Irrelevant = "irrelevant"
	Unknown    = "unknown"
)

// Thresholds on the model's probabilities, the starting points its docs
// suggest: at least Yes is a yes, at most No is a no, anything between is not
// sure.
const (
	Yes = 0.7
	No  = 0.3
)

// Verdict holds the model's probabilities (0 to 1) that a post is drama, that
// it is breaking news, and that it concerns Vietnam: it is about Vietnamese
// people (in Vietnam or abroad) or about something that happened in Vietnam.
type Verdict struct {
	Drama   float64
	News    float64
	Vietnam float64
}

// Relevance turns the probabilities into the stored label. A post is relevant
// when it is drama or breaking news AND concerns Vietnam; irrelevant when it
// is clearly neither drama nor news, or clearly does not concern Vietnam;
// anything between is left to the editor ("unknown").
func (v Verdict) Relevance() string {
	switch {
	case (v.Drama <= No && v.News <= No) || v.Vietnam <= No:
		return Irrelevant
	case (v.Drama >= Yes || v.News >= Yes) && v.Vietnam >= Yes:
		return Relevant
	default:
		return Unknown
	}
}

// Judge asks the model about one post's text.
type Judge interface {
	Judge(ctx context.Context, text string) (Verdict, error)
}

const (
	// BatchSize is how many posts one pass judges.
	BatchSize = 50
	// MaxRunes bounds the text sent for one post: enough to judge it, far below the model's limit.
	MaxRunes = 8000
	// Every is how often the loop looks for posts to judge.
	Every = 15 * time.Second
	// RetryAfter is how long the loop waits after a failed pass (bad key, rate limit, model down).
	RetryAfter = 5 * time.Minute
)

// Service judges the drafts not judged yet.
type Service struct {
	pool   *pgxpool.Pool
	judge  Judge
	logger *slog.Logger
}

func NewService(pool *pgxpool.Pool, judge Judge, logger *slog.Logger) *Service {
	return &Service{pool: pool, judge: judge, logger: logger}
}

// RunOnce judges up to BatchSize drafts and returns how many it labelled. It
// stops at the first failure (the posts left stay unjudged and are taken by a
// later pass), and does nothing while automation is switched off in the settings.
func (s *Service) RunOnce(ctx context.Context) (int, error) {
	settings, err := setting.NewService(s.pool).Get(ctx)
	if err != nil {
		return 0, err
	}
	if !settings.AutomationEnabled {
		return 0, nil
	}
	q := sqlc.New(s.pool)
	posts, err := q.ListUnclassifiedPosts(ctx, BatchSize)
	if err != nil {
		return 0, err
	}
	done := 0
	for _, p := range posts {
		verdict, err := s.judge.Judge(ctx, Text(p.Summary, p.Content))
		if err != nil {
			return done, err
		}
		if err := q.SetPostRelevance(ctx, sqlc.SetPostRelevanceParams{ID: p.ID, Relevance: verdict.Relevance()}); err != nil {
			return done, err
		}
		done++
	}
	return done, nil
}

// Text is what the model reads of a post: its text as crawled (the title is
// only added when it is not already the text's beginning, as on manual
// posts), cut to MaxRunes.
func Text(title, content string) string {
	text := strings.TrimSpace(content)
	if title = strings.TrimSpace(title); title != "" && !strings.HasPrefix(text, strings.TrimSuffix(title, "…")) {
		text = strings.TrimSpace(title + "\n\n" + text)
	}
	if utf8.RuneCountInString(text) > MaxRunes {
		text = string([]rune(text)[:MaxRunes])
	}
	return text
}

// Loop judges new drafts until ctx is done: a pass every interval, and a
// longer wait after a failed one so a rejected key or a rate limit is not
// hammered.
func Loop(ctx context.Context, svc *Service, every, retryAfter time.Duration, logger *slog.Logger) {
	for {
		wait := every
		n, err := svc.RunOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.ErrorContext(ctx, "classify posts", "err", err, "classified", n, "retry_in", retryAfter.String())
			wait = retryAfter
		case n > 0:
			logger.InfoContext(ctx, "posts classified", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
