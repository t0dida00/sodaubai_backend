package post

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"dramadar-backend/internal/textmatch"
)

// ErrNotFound is returned when no published post has the given id.
var ErrNotFound = errors.New("post not found")

// RelatedLimit is the number of related posts shown on the detail page.
const RelatedLimit = 4

// Filter is what the store can filter on directly.
type Filter struct {
	// From and Before bound PostedAt (inclusive / exclusive); nil = unbounded.
	From, Before *time.Time
	// Category is a category value or CategoryAll.
	Category string
	// Patterns are SQL LIKE patterns that the folded search text must all
	// match: a superset of the real keyword matches.
	Patterns []string
}

// Store reads published posts.
type Store interface {
	// ListPublished returns the posts matching f, oldest first (ties in
	// insertion order).
	ListPublished(ctx context.Context, f Filter) ([]Post, error)
	CountPublished(ctx context.Context, from, before *time.Time) (int, error)
	// GetPublished returns ErrNotFound if there is no such published post.
	GetPublished(ctx context.Context, id string) (Detail, error)
	ListPublishedIDs(ctx context.Context) ([]string, error)
	// ListRelated returns up to limit other posts, those sharing the most
	// tags first (newest first on ties), then the newest ones.
	ListRelated(ctx context.Context, id string, tags []string, limit int) ([]Post, error)
}

// Service implements the public post queries.
type Service struct {
	store Store
	now   func() time.Time
}

// NewService creates a Service; now is the clock used for time ranges.
func NewService(store Store, now func() time.Time) *Service {
	return &Service{store: store, now: now}
}

// List returns one page of posts matching q. Every keyword must match (see
// textmatch); with several keywords, posts containing them as a contiguous
// phrase come first, each group keeping the time order.
func (s *Service) List(ctx context.Context, q Query) (ListResponse, error) {
	from, before := rangeBounds(q.Range, s.now())

	terms := textmatch.ParseTerms(q.Q)
	patterns := make([]string, len(terms))
	for i, t := range terms {
		patterns[i] = "%" + escapeLike(string(t.Folded)) + "%"
	}

	candidates, err := s.store.ListPublished(ctx, Filter{From: from, Before: before, Category: q.Category, Patterns: patterns})
	if err != nil {
		return ListResponse{}, err
	}
	total, err := s.store.CountPublished(ctx, from, before)
	if err != nil {
		return ListResponse{}, err
	}

	texts := make(map[string]textmatch.Text, len(candidates))
	matched := make([]Post, 0, len(candidates))
	for _, p := range candidates {
		text := textmatch.Prepare(SearchText(p))
		if matchesAll(text, terms) {
			texts[p.ID] = text
			matched = append(matched, p)
		}
	}

	// Sorted by when the post went up on the site, not by when it was written on the
	// platform: a post an editor has just published belongs at the top even when the
	// original is older (decided 2026-12-11).
	if q.Sort != SortOldest {
		slices.SortStableFunc(matched, func(a, b Post) int { return b.PublishedAt.Compare(a.PublishedAt) })
	}
	if len(terms) > 1 {
		phrase := textmatch.Phrase(terms)
		slices.SortStableFunc(matched, func(a, b Post) int {
			return boolRank(texts[b.ID].Contains(phrase)) - boolRank(texts[a.ID].Contains(phrase))
		})
	}

	pageCount := max(1, (len(matched)+PageSize-1)/PageSize)
	page := min(q.Page, pageCount)
	start := min((page-1)*PageSize, len(matched))
	end := min(page*PageSize, len(matched))

	return ListResponse{
		Items:    matched[start:end],
		Total:    total,
		Matched:  len(matched),
		Page:     page,
		PageSize: PageSize,
	}, nil
}

// Get returns a published post with its details.
func (s *Service) Get(ctx context.Context, id string) (Detail, error) {
	return s.store.GetPublished(ctx, id)
}

// IDs returns the ids of every published post (for prerendering and the sitemap).
func (s *Service) IDs(ctx context.Context) ([]string, error) {
	return s.store.ListPublishedIDs(ctx)
}

// Related returns the posts shown under a post's detail page.
func (s *Service) Related(ctx context.Context, id string) ([]Post, error) {
	p, err := s.store.GetPublished(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.store.ListRelated(ctx, id, p.Tags, RelatedLimit)
}

// rangeBounds converts a time range into PostedAt bounds relative to now.
// "today" is the calendar day in Vietnam time; "7d"/"30d" include every post
// at most that old.
func rangeBounds(r string, now time.Time) (from, before *time.Time) {
	switch r {
	case RangeToday:
		d := now.In(vietnam)
		start := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, vietnam)
		end := start.AddDate(0, 0, 1)
		return &start, &end
	case Range7d:
		t := now.Add(-7 * 24 * time.Hour)
		return &t, nil
	case Range30d:
		t := now.Add(-30 * 24 * time.Hour)
		return &t, nil
	default:
		return nil, nil
	}
}

func matchesAll(text textmatch.Text, terms []textmatch.Term) bool {
	for _, t := range terms {
		if !text.Contains(t) {
			return false
		}
	}
	return true
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

// escapeLike escapes the LIKE wildcards (with the default \ escape character).
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLike(s string) string { return likeEscaper.Replace(s) }
