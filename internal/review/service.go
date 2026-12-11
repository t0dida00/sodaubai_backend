package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/keyword"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/textmatch"
)

var (
	// ErrNotFound is returned for an unknown post id.
	ErrNotFound = errors.New("post not found")
	// ErrInvalidState is returned for an unknown state name.
	ErrInvalidState = errors.New("invalid state")
	// ErrInvalidFilter is returned for an unknown relevance or origin in a list filter.
	ErrInvalidFilter = errors.New("invalid filter")
)

// TransitionError is returned when a post cannot move to the requested state.
type TransitionError struct {
	From, To string
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("cannot move post from %s to %s", e.From, e.To)
}

// Service implements the editorial operations.
type Service struct {
	pool *pgxpool.Pool
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Filter narrows a list of posts; an empty field does not filter.
type Filter struct {
	// Relevance is the classifier's label: relevant, irrelevant or unknown.
	Relevance string
	// GroupID is the channel the post comes from.
	GroupID string
	// Origin is "ai" (crawled) or "manual" (typed in by an editor).
	Origin string
	// Title is words to find in the title, with or without diacritics.
	Title string
}

var (
	relevances = []string{"relevant", "irrelevant", "unknown"}
	origins    = []string{"ai", "manual"}
)

// optional is nil for "not filtered".
func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// List returns one page of the posts in state that match the filter, with
// the count of every state within the same filter.
func (s *Service) List(ctx context.Context, state string, page int, f Filter) (ListResponse, error) {
	if !slices.Contains(States, state) {
		return ListResponse{}, ErrInvalidState
	}
	if (f.Relevance != "" && !slices.Contains(relevances, f.Relevance)) || (f.Origin != "" && !slices.Contains(origins, f.Origin)) {
		return ListResponse{}, ErrInvalidFilter
	}
	// The title is matched folded (no diacritics, lowercase), like the public search
	title := optional(textmatch.Fold(strings.Join(strings.Fields(f.Title), " ")))
	q := sqlc.New(s.pool)

	countRows, err := q.CountPostsByState(ctx, sqlc.CountPostsByStateParams{
		Relevance: optional(f.Relevance), GroupID: optional(f.GroupID), Origin: optional(f.Origin), Title: title,
	})
	if err != nil {
		return ListResponse{}, err
	}
	counts := make(map[string]int, len(States))
	for _, st := range States {
		counts[st] = 0
	}
	for _, r := range countRows {
		counts[string(r.State)] = int(r.Count)
	}

	total := counts[state]
	pageCount := max(1, (total+PageSize-1)/PageSize)
	page = min(max(page, 1), pageCount)

	rows, err := q.ListPostsByState(ctx, sqlc.ListPostsByStateParams{
		State: sqlc.PostState(state), MaxItems: PageSize, Skip: int32((page - 1) * PageSize),
		Relevance: optional(f.Relevance), GroupID: optional(f.GroupID), Origin: optional(f.Origin), Title: title,
	})
	if err != nil {
		return ListResponse{}, err
	}
	items := make([]Summary, len(rows))
	for i, r := range rows {
		items[i] = Summary{
			ID: r.ID, State: string(r.State), PostedAt: post.InVietnam(r.PostedAt), UpdatedAt: post.InVietnam(r.UpdatedAt),
			Subject: subject(r.SubjectName, r.SubjectKind), Location: r.Location, Summary: r.Summary,
			Tags: nonNil(r.Tags), Categories: nonNil(r.Categories), Status: r.VerifyStatus,
			Group: r.GroupName, URL: r.Url, Relevance: r.Relevance, Origin: r.Origin,
			Participants: nonNil(r.Participants), Duplicates: int(r.Duplicates), Author: r.Author,
			Removal: removalOf(r.RemovalReason, r.RemovalNote),
		}
		// timestamptz, or NULL for posts the system never rejects (sqlc cannot type the CASE)
		if last, ok := r.LastActivityAt.(time.Time); ok {
			at := post.InVietnam(last.Add(DraftPatience))
			items[i].ExpiresAt = &at
		}
	}
	res := ListResponse{Items: items, Total: total, Page: page, PageSize: PageSize, Counts: counts}
	if state == StateDraft {
		if res.ExpiringDrafts, err = s.ExpiringDrafts(ctx, time.Now()); err != nil {
			return ListResponse{}, err
		}
	}
	return res, nil
}

// Get returns a post in any state, with its history.
func (s *Service) Get(ctx context.Context, id string) (Post, error) {
	return getPost(ctx, sqlc.New(s.pool), id)
}

func getPost(ctx context.Context, q *sqlc.Queries, id string) (Post, error) {
	r, err := q.GetAdminPost(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Post{}, ErrNotFound
	}
	if err != nil {
		return Post{}, err
	}

	mediaRows, err := q.ListAllMedia(ctx, id)
	if err != nil {
		return Post{}, err
	}
	media := make([]MediaItem, len(mediaRows))
	for i, m := range mediaRows {
		media[i] = MediaItem{
			MediaItem: post.MediaItem{
				ID: m.ID, Type: m.Type, Src: m.Src, Width: int(m.Width), Height: int(m.Height),
				FallbackSrc: post.StoredURL(m.StoredKey), FallbackPoster: post.StoredURL(m.StoredPosterKey),
			},
			Redaction: m.Redaction,
		}
		if m.Poster != nil {
			media[i].Poster = *m.Poster
		}
	}

	linkRows, err := q.ListVerifiedLinks(ctx, id)
	if err != nil {
		return Post{}, err
	}
	links := make([]post.VerifiedLink, len(linkRows))
	for i, l := range linkRows {
		links[i] = post.VerifiedLink{Title: l.Title, Publisher: l.Publisher, URL: l.Url, PublishedAt: post.InVietnam(l.PublishedAt)}
	}

	auditRows, err := q.ListPostAudit(ctx, &id)
	if err != nil {
		return Post{}, err
	}
	history := make([]AuditEntry, len(auditRows))
	for i, a := range auditRows {
		history[i] = AuditEntry{Action: a.Action, Details: a.Details, Editor: a.EditorName, At: post.InVietnam(a.CreatedAt)}
	}

	state := string(r.State)
	return Post{
		ID: r.ID, State: state, Origin: r.Origin,
		PostedAt: post.InVietnam(r.PostedAt), CreatedAt: post.InVietnam(r.CreatedAt), UpdatedAt: post.InVietnam(r.UpdatedAt),
		PublishedAt: inVietnamPtr(r.PublishedAt), ReviewedAt: inVietnamPtr(r.ReviewedAt), ReviewedBy: r.ReviewedByName,
		Subject: subject(r.SubjectName, r.SubjectKind), Location: r.Location, Summary: r.Summary,
		Content: r.Content,
		Tags:    nonNil(r.Tags), Categories: nonNil(r.Categories), Participants: nonNil(r.Participants), Author: r.Author,
		Removal:   removalOf(r.RemovalReason, r.RemovalNote),
		Status:    r.VerifyStatus,
		AISummary: post.AISummary{Text: r.AiSummary},
		Source:    post.Source{Group: r.GroupName, URL: r.SourceUrl, Logo: r.GroupLogo},
		Archive: post.Archive{
			FirstCrawledAt: post.InVietnam(r.FirstCrawledAt), LastUpdatedAt: post.InVietnam(r.LastCrawledAt),
			ExternalID: r.ExternalID, OriginalExists: r.OriginalExists,
		},
		Media: media, VerifiedLinks: links,
		AllowedStates: nonNil(transitions[state]),
		History:       history,
	}, nil
}

// allowedTopics is every topic value a post may carry: the ones built into the
// code and the ones editors have added themselves.
func (s *Service) allowedTopics(ctx context.Context) ([]string, error) {
	rows, err := sqlc.New(s.pool).ListCustomTopics(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make([]string, 0, len(post.Categories)+len(rows))
	allowed = append(allowed, post.Categories...)
	for _, r := range rows {
		allowed = append(allowed, r.Value)
	}
	return allowed, nil
}

// Update replaces the editable content of a post.
func (s *Service) Update(ctx context.Context, editor auth.Editor, id string, u Update) (Post, error) {
	allowed, err := s.allowedTopics(ctx)
	if err != nil {
		return Post{}, err
	}
	if err := normalizeUpdate(&u, allowed); err != nil {
		return Post{}, err
	}
	return s.inTx(ctx, editor, id, func(q *sqlc.Queries, before Post, groupName string) (string, any, error) {
		subjectName, subjectKind := (*string)(nil), (*string)(nil)
		if u.Subject != nil {
			subjectName, subjectKind = &u.Subject.Name, &u.Subject.Kind
		}
		searchText := post.SearchText(post.Post{
			Summary: u.Summary, Location: u.Location, Subject: u.Subject, Tags: u.Tags, Source: post.Source{Group: groupName},
		})
		err := q.UpdatePostContent(ctx, sqlc.UpdatePostContentParams{
			ID: id, SubjectName: subjectName, SubjectKind: subjectKind, Location: u.Location, Summary: u.Summary,
			Tags: u.Tags, Categories: u.Categories, VerifyStatus: u.Status,
			SearchFolded: textmatch.Fold(searchText),
		})
		return "update", map[string]any{"fields": changedFields(before, u)}, err
	})
}

// SetState moves a post to another state, if the workflow allows it.
func (s *Service) SetState(ctx context.Context, editor auth.Editor, id, to string, removal Removal) (Post, error) {
	return s.setState(ctx, editor, id, to, removal, "")
}

// SetStateVia is SetState for a change made somewhere else than the admin
// ("telegram"), which the post's history then says.
func (s *Service) SetStateVia(ctx context.Context, editor auth.Editor, id, to string, removal Removal, via string) (Post, error) {
	return s.setState(ctx, editor, id, to, removal, via)
}

func (s *Service) setState(ctx context.Context, editor auth.Editor, id, to string, removal Removal, via string) (Post, error) {
	if !slices.Contains(States, to) {
		return Post{}, ErrInvalidState
	}
	// Taking a post down needs a reason (and a note when it is "other")
	var reason *string
	if to == StateRemoved {
		removal.Note = strings.TrimSpace(removal.Note)
		switch {
		case !slices.Contains(RemovalReasons, removal.Reason):
			return Post{}, &ValidationError{Message: "Choose a reason for denying the post"}
		case removal.Reason == "other" && removal.Note == "":
			return Post{}, &ValidationError{Message: "Explain the reason when choosing “Khác” (other)"}
		case utf8.RuneCountInString(removal.Note) > 500:
			return Post{}, &ValidationError{Message: "The reason note can have at most 500 characters"}
		}
		reason = &removal.Reason
	}
	return s.inTx(ctx, editor, id, func(q *sqlc.Queries, before Post, _ string) (string, any, error) {
		if !slices.Contains(transitions[before.State], to) {
			return "", nil, &TransitionError{From: before.State, To: to}
		}
		err := q.SetPostState(ctx, sqlc.SetPostStateParams{
			ID: id, State: sqlc.PostState(to), EditorID: editorID(editor), RemovalReason: reason, RemovalNote: removal.Note,
		})
		if err != nil {
			return "", nil, err
		}
		// A post that came from a suggestion settles its request too: once the draft is
		// published or rejected there is nothing left for an editor to decide, so it
		// leaves the Open tab by itself (decided 2026-12-11).
		if to != StateDraft {
			requestStatus := "dismissed"
			if to == StatePublished {
				requestStatus = "done"
			}
			if _, err := q.ClosePostRequestsOfPost(ctx, sqlc.ClosePostRequestsOfPostParams{
				PostID: &id, Status: requestStatus, EditorID: editorID(editor),
			}); err != nil {
				return "", nil, err
			}
		}
		details := map[string]string{"from": before.State, "to": to}
		if reason != nil {
			details["reason"], details["note"] = *reason, removal.Note
		}
		if via != "" {
			details["via"] = via
		}
		return "state", details, err
	})
}

// SetLinks replaces the news links of a post.
func (s *Service) SetLinks(ctx context.Context, editor auth.Editor, id string, links []LinkInput) (Post, error) {
	if err := normalizeLinks(links); err != nil {
		return Post{}, err
	}
	return s.inTx(ctx, editor, id, func(q *sqlc.Queries, _ Post, _ string) (string, any, error) {
		if err := q.DeleteVerifiedLinks(ctx, id); err != nil {
			return "", nil, err
		}
		for i, l := range links {
			if err := q.InsertVerifiedLink(ctx, sqlc.InsertVerifiedLinkParams{
				PostID: id, Position: int32(i), Title: l.Title, Publisher: l.Publisher, Url: l.URL, PublishedAt: l.PublishedAt,
			}); err != nil {
				return "", nil, err
			}
		}
		return "links", map[string]int{"count": len(links)}, q.TouchPost(ctx, id)
	})
}

// change applies one editorial change inside a transaction and returns the
// audit action and details.
type change func(q *sqlc.Queries, before Post, groupName string) (action string, details any, err error)

// inTx locks the post, applies fn, records the audit entry and returns the
// post as it is after the change.
func (s *Service) inTx(ctx context.Context, editor auth.Editor, id string, fn change) (Post, error) {
	var after Post
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		locked, err := q.LockPostState(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		before, err := getPost(ctx, q, id)
		if err != nil {
			return err
		}

		action, details, err := fn(q, before, locked.GroupName)
		if err != nil {
			return err
		}
		detailsJSON, err := json.Marshal(details)
		if err != nil {
			return err
		}
		if err := q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: editorID(editor), Action: action, PostID: &id, Details: detailsJSON}); err != nil {
			return err
		}

		after, err = getPost(ctx, q, id)
		if err != nil {
			return err
		}
		// A change to a public post (or one leaving or entering the public site) changes its keywords
		if before.State == StatePublished || after.State == StatePublished {
			return keyword.Refresh(ctx, q)
		}
		return nil
	})
	return after, err
}

// editorID is the editor a change is recorded under, or nil for the system
// itself (an empty Editor: the automatic rejection, a press on a Telegram
// button). The admin shows those as SYSTEM_ACTOR.
func editorID(editor auth.Editor) *int64 {
	if editor.ID == 0 {
		return nil
	}
	return &editor.ID
}

// changedFields names the fields u changes compared to p, for the audit log.
func changedFields(p Post, u Update) []string {
	changed := []string{}
	add := func(name string, differs bool) {
		if differs {
			changed = append(changed, name)
		}
	}
	add("subject", !equalSubject(p.Subject, u.Subject))
	add("location", p.Location != u.Location)
	add("summary", p.Summary != u.Summary)
	add("tags", !slices.Equal(p.Tags, u.Tags))
	// Categories are a set: the admin form sends them in display order, which is not an edit
	add("categories", !sameSet(p.Categories, u.Categories))
	add("status", p.Status != u.Status)
	return changed
}

// sameSet reports whether a and b hold the same values, ignoring order (both are free of duplicates).
func sameSet(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(v string) bool { return !slices.Contains(b, v) })
}

func equalSubject(a, b *post.Subject) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func subject(name, kind *string) *post.Subject {
	if name == nil || kind == nil {
		return nil
	}
	return &post.Subject{Name: *name, Kind: *kind}
}

func inVietnamPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := post.InVietnam(*t)
	return &v
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
