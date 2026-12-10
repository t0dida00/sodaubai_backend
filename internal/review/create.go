package review

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/textmatch"
)

// Create stores a post typed in by an editor as a draft and returns it. The
// pasted text is the post's content, published as is like a crawled post.
func (s *Service) Create(ctx context.Context, editor auth.Editor, in NewPost) (Post, error) {
	allowed, err := s.allowedTopics(ctx)
	if err != nil {
		return Post{}, err
	}
	if err := normalizeNewPost(&in, time.Now(), allowed); err != nil {
		return Post{}, err
	}
	id, err := newManualID()
	if err != nil {
		return Post{}, err
	}

	var created Post
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		groupName, err := q.GroupName(ctx, in.GroupID)
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("The channel does not exist")
		}
		if err != nil {
			return err
		}

		hash := sha256.Sum256([]byte(in.Content))
		searchText := post.SearchText(post.Post{Summary: in.Summary, Location: in.Location, Tags: in.Tags, Source: post.Source{Group: groupName}})
		if err := q.CreateManualPost(ctx, sqlc.CreateManualPostParams{
			ID: id, GroupID: in.GroupID, ExternalID: "manual-" + id, Url: in.URL, CreatedBy: &editor.ID,
			PostedAt: in.PostedAt, Location: in.Location, Summary: in.Summary,
			Content: in.Content, ContentHash: hex.EncodeToString(hash[:]), Tags: in.Tags, Categories: in.Categories,
			SearchFolded: textmatch.Fold(searchText),
		}); err != nil {
			return err
		}
		details, err := json.Marshal(map[string]string{"origin": "manual"})
		if err != nil {
			return err
		}
		if err := q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: &editor.ID, Action: "create", PostID: &id, Details: details}); err != nil {
			return err
		}
		created, err = getPost(ctx, q, id)
		return err
	})
	return created, err
}

// normalizeNewPost checks a manual post. allowed is every topic value a post
// may carry: the built-in ones and the ones editors have added.
func normalizeNewPost(in *NewPost, now time.Time, allowed []string) error {
	in.GroupID = strings.TrimSpace(in.GroupID)
	in.URL = strings.TrimSpace(in.URL)
	in.Content = strings.TrimSpace(in.Content)
	in.Summary = strings.TrimSpace(in.Summary)
	in.Location = strings.TrimSpace(in.Location)

	if in.GroupID == "" {
		return invalid("Choose the post's channel")
	}
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return invalid("The original post link must start with http:// or https://")
	}
	if in.PostedAt.IsZero() {
		return invalid("Enter when the original was posted")
	}
	if in.PostedAt.After(now.Add(time.Hour)) {
		return invalid("The original's posting time cannot be in the future")
	}
	if in.Content == "" {
		return invalid("Paste the original post's text")
	}
	if utf8.RuneCountInString(in.Content) > maxContent {
		return invalid("The text can have at most %d characters", maxContent)
	}
	if in.Summary == "" {
		return invalid("The title cannot be empty")
	}
	tags, err := normalizeTags(in.Tags)
	if err != nil {
		return err
	}
	in.Tags = tags
	if utf8.RuneCountInString(in.Summary) > maxSummary {
		return invalid("The title can have at most %d characters", maxSummary)
	}
	if utf8.RuneCountInString(in.Location) > maxLocation {
		return invalid("The location can have at most %d characters", maxLocation)
	}
	if len(in.Categories) == 0 {
		return invalid("Choose at least one topic")
	}
	categories := []string{}
	for _, c := range in.Categories {
		if !slices.Contains(allowed, c) {
			return invalid("Unknown topic: %s", c)
		}
		if !slices.Contains(categories, c) {
			categories = append(categories, c)
		}
	}
	in.Categories = categories
	return nil
}

// newManualID returns an id like "m-3f9a1c2e" (the "m-" prefix marks manual posts).
func newManualID() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "m-" + hex.EncodeToString(b), nil
}
