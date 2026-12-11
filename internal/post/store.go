package post

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/db/sqlc"
)

// PGStore is the PostgreSQL implementation of Store.
type PGStore struct {
	q *sqlc.Queries
}

// NewPGStore creates a store on top of a connection pool or transaction.
func NewPGStore(conn sqlc.DBTX) *PGStore {
	return &PGStore{q: sqlc.New(conn)}
}

var _ Store = (*PGStore)(nil)

func (s *PGStore) ListPublished(ctx context.Context, f Filter) ([]Post, error) {
	rows, err := s.q.ListPublishedPosts(ctx, sqlc.ListPublishedPostsParams{
		PostedFrom:   f.From,
		PostedBefore: f.Before,
		Category:     f.Category,
		Patterns:     nonNil(f.Patterns),
	})
	if err != nil {
		return nil, err
	}
	posts := make([]Post, len(rows))
	for i, r := range rows {
		posts[i] = newPost(r.ID, r.PostedAt, r.PublishedAt, r.SubjectName, r.SubjectKind, r.Location, r.Summary,
			r.Tags, r.Categories, r.VerifyStatus, r.GroupName, r.SourceUrl, r.GroupLogo)
	}
	return posts, nil
}

func (s *PGStore) CountPublished(ctx context.Context, from, before *time.Time) (int, error) {
	n, err := s.q.CountPublishedPosts(ctx, sqlc.CountPublishedPostsParams{PostedFrom: from, PostedBefore: before})
	return int(n), err
}

func (s *PGStore) GetPublished(ctx context.Context, id string) (Detail, error) {
	r, err := s.q.GetPublishedPost(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Detail{}, ErrNotFound
	}
	if err != nil {
		return Detail{}, err
	}

	mediaRows, err := s.q.ListServableMedia(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	media := make([]MediaItem, len(mediaRows))
	for i, m := range mediaRows {
		media[i] = MediaItem{
			ID: m.ID, Type: m.Type, Src: m.Src, Width: int(m.Width), Height: int(m.Height),
			FallbackSrc: StoredURL(m.StoredKey), FallbackPoster: StoredURL(m.StoredPosterKey),
		}
		if m.Poster != nil {
			media[i].Poster = *m.Poster
		}
	}

	linkRows, err := s.q.ListVerifiedLinks(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	links := make([]VerifiedLink, len(linkRows))
	for i, l := range linkRows {
		links[i] = VerifiedLink{Title: l.Title, Publisher: l.Publisher, URL: l.Url, PublishedAt: InVietnam(l.PublishedAt)}
	}

	return Detail{
		Post: newPost(r.ID, r.PostedAt, r.PublishedAt, r.SubjectName, r.SubjectKind, r.Location, r.Summary,
			r.Tags, r.Categories, r.VerifyStatus, r.GroupName, r.SourceUrl, r.GroupLogo),
		Content:   r.Content,
		Author:    r.Author,
		Media:     media,
		AISummary: AISummary{Text: r.AiSummary},
		Archive: Archive{
			FirstCrawledAt: InVietnam(r.FirstCrawledAt),
			LastUpdatedAt:  InVietnam(r.LastCrawledAt),
			ExternalID:     r.ExternalID,
			OriginalExists: r.OriginalExists,
		},
		VerifiedLinks: links,
	}, nil
}

func (s *PGStore) ListPublishedIDs(ctx context.Context) ([]string, error) {
	return s.q.ListPublishedPostIDs(ctx)
}

func (s *PGStore) ListRelated(ctx context.Context, id string, tags []string, limit int) ([]Post, error) {
	rows, err := s.q.ListRelatedPosts(ctx, sqlc.ListRelatedPostsParams{ID: id, Tags: nonNil(tags), MaxItems: int32(limit)})
	if err != nil {
		return nil, err
	}
	posts := make([]Post, len(rows))
	for i, r := range rows {
		posts[i] = newPost(r.ID, r.PostedAt, r.PublishedAt, r.SubjectName, r.SubjectKind, r.Location, r.Summary,
			r.Tags, r.Categories, r.VerifyStatus, r.GroupName, r.SourceUrl, r.GroupLogo)
	}
	return posts, nil
}

// newPost builds a Post from the columns shared by every post query.
func newPost(id string, postedAt, publishedAt time.Time, subjectName, subjectKind *string, location, summary string,
	tags, categories []string, status, group, url string, logo *string,
) Post {
	p := Post{
		ID:          id,
		PostedAt:    InVietnam(postedAt),
		PublishedAt: InVietnam(publishedAt),
		Location:    location,
		Summary:     summary,
		Tags:        nonNil(tags),
		Categories:  nonNil(categories),
		Status:      status,
		Source:      Source{Group: group, URL: url, Logo: logo},
	}
	if subjectName != nil && subjectKind != nil {
		p.Subject = &Subject{Name: *subjectName, Kind: *subjectKind}
	}
	return p
}

// nonNil turns a nil slice into an empty one, so it encodes as [] not null.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
