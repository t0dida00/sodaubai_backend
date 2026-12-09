// Package group covers the social media groups the system follows; it serves
// GET /meta (dramarada src/types/post.ts MetaResponse — keep in sync).
package group

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
)

// TrackedGroup is a followed group as shown in the UI.
type TrackedGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// URL is the group's page on the social network.
	URL string `json:"url"`
	// Logo is nil when the UI should draw initials.
	Logo *string `json:"logo"`
	// FallbackLogo is our own copy of the avatar, used when Logo's address
	// stops working; absent until the copy exists.
	FallbackLogo string `json:"fallbackLogo,omitempty"`
	Members      int    `json:"members"`
	// PostCount is the number of published posts from this group.
	PostCount int `json:"postCount"`
}

// MetaResponse is the body of GET /meta.
type MetaResponse struct {
	LastUpdated    time.Time      `json:"lastUpdated"`
	GroupsFollowed int            `json:"groupsFollowed"`
	Groups         []TrackedGroup `json:"groups"`
	// Topics are the topics that have published posts, in the order of
	// post.Categories; empty without posts.
	Topics []TopicCount `json:"topics"`
	// Keywords are suggested on the home page: the subjects and places the
	// most published posts are about, at most HomeKeywords; empty without posts.
	Keywords []string `json:"keywords"`
}

// TopicCount is a topic with its number of published posts.
type TopicCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// HomeKeywords is the most keywords suggested (HOME_KEYWORDS in the frontend).
const HomeKeywords = 5

// Service builds the meta response.
type Service struct {
	q   *sqlc.Queries
	now func() time.Time
}

// NewService creates a Service; now is used as lastUpdated before any crawl.
func NewService(conn sqlc.DBTX, now func() time.Time) *Service {
	return &Service{q: sqlc.New(conn), now: now}
}

// Meta returns the active groups (largest first) and the last crawl time.
func (s *Service) Meta(ctx context.Context) (MetaResponse, error) {
	rows, err := s.q.ListGroupsWithPostCounts(ctx)
	if err != nil {
		return MetaResponse{}, err
	}
	groups := make([]TrackedGroup, len(rows))
	for i, r := range rows {
		groups[i] = TrackedGroup{
			ID: r.ID, Name: r.Name, URL: r.Url, Logo: r.Logo, FallbackLogo: post.StoredURL(r.LogoStoredKey),
			Members: int(r.Members), PostCount: int(r.PostCount),
		}
	}

	lastUpdated := s.now()
	last, err := s.q.LastCrawledAt(ctx)
	switch {
	case err == nil && last != nil:
		lastUpdated = *last
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return MetaResponse{}, err
	}

	counts, err := s.q.CountPostsByTopic(ctx)
	if err != nil {
		return MetaResponse{}, err
	}
	byTopic := make(map[string]int, len(counts))
	for _, c := range counts {
		byTopic[c.Value] = int(c.Posts)
	}
	topics := []TopicCount{}
	for _, value := range post.Categories { // known topics only, in their fixed order
		if n := byTopic[value]; n > 0 {
			topics = append(topics, TopicCount{Value: value, Count: n})
		}
	}

	keywords, err := s.q.ListPostKeywords(ctx, HomeKeywords)
	if err != nil {
		return MetaResponse{}, err
	}
	if keywords == nil {
		keywords = []string{}
	}

	return MetaResponse{
		LastUpdated: post.InVietnam(lastUpdated), GroupsFollowed: len(groups), Groups: groups,
		Topics: topics, Keywords: keywords,
	}, nil
}

// Register mounts GET /meta on r.
func Register(r *httpx.Router, svc *Service, logger *slog.Logger) {
	r.Handle(http.MethodGet, "/meta", func(w http.ResponseWriter, req *http.Request) {
		meta, err := svc.Meta(req.Context())
		if err != nil {
			httpx.InternalError(w, req, logger, err)
			return
		}
		httpx.JSON(w, http.StatusOK, meta)
	})
}
