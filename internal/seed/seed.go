// Package seed loads the frontend's mock data (testdata/mock/data.json,
// produced by tools/export-mock) into the database as published posts. It is
// used by cmd/seed for local development and by the contract tests.
package seed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/keyword"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/textmatch"
)

// Data is the content of testdata/mock/data.json, plus optional drafts.
type Data struct {
	// LastUpdated is the mock's fixed "now" (LAST_UPDATED in the frontend).
	LastUpdated time.Time `json:"lastUpdated"`
	Groups      []Group   `json:"groups"`
	// Posts are seeded as published, with every media item blurred.
	Posts []post.Detail `json:"posts"`
	// Drafts are posts awaiting review (testdata/mock/drafts.json, see LoadDraftsFile).
	Drafts []Draft `json:"drafts"`
	// Operations fill the admin's automation screens (testdata/mock/operations.json); optional.
	Operations *Operations `json:"-"`
}

// Operations are crawler accounts, workers, automation runs and searches, with
// times given in minutes before LastUpdated.
type Operations struct {
	Bots []struct {
		Label   string `json:"label"`
		Account string `json:"account"`
		// Channels are the ids of the groups this account reads.
		Channels       []string `json:"channels"`
		SecretRef      string   `json:"secretRef"`
		Status         string   `json:"status"`
		StatusMessage  *string  `json:"statusMessage"`
		UsedMinutesAgo *int     `json:"usedMinutesAgo"`
	} `json:"bots"`
	Workers []struct {
		ID                string `json:"id"`
		Kind              string `json:"kind"`
		Version           string `json:"version"`
		StartedMinutesAgo int    `json:"startedMinutesAgo"`
		SeenMinutesAgo    int    `json:"seenMinutesAgo"`
	} `json:"workers"`
	Runs []struct {
		Kind       string  `json:"kind"`
		Status     string  `json:"status"`
		Group      *string `json:"group"`
		PostID     *string `json:"postId"`
		Bot        *string `json:"bot"`
		Items      int     `json:"items"`
		Message    *string `json:"message"`
		MinutesAgo int     `json:"minutesAgo"`
		Seconds    int     `json:"seconds"`
	} `json:"runs"`
	Searches []struct {
		Query string `json:"query"`
		Count int    `json:"count"`
	} `json:"searches"`
}

// LoadOperationsFile reads an operations file.
func LoadOperationsFile(path string) (*Operations, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var o Operations
	if err := json.Unmarshal(b, &o); err != nil {
		return nil, fmt.Errorf("decode operations: %w", err)
	}
	return &o, nil
}

// Draft is a not-yet-published post. Its content is the crawled text, which
// may contain (fake) private names.
type Draft struct {
	post.Detail
	// State is "draft" or "rejected".
	State string `json:"state"`
	// Media shadows Detail.Media to carry each item's redaction state.
	Media []DraftMedia `json:"media"`
}

// DraftMedia is a media item with its redaction state.
type DraftMedia struct {
	post.MediaItem
	Redaction string `json:"redaction"`
}

// Group is a tracked group as exported from the mock.
type Group struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	URL     string  `json:"url"`
	Logo    *string `json:"logo"`
	Members int     `json:"members"`
}

// LoadFile reads a data file.
func LoadFile(path string) (Data, error) {
	f, err := os.Open(path)
	if err != nil {
		return Data{}, err
	}
	defer f.Close()
	return Load(f)
}

// LoadDraftsFile reads a drafts file ({"drafts": [...]}).
func LoadDraftsFile(path string) ([]Draft, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var d struct {
		Drafts []Draft `json:"drafts"`
	}
	if err := json.NewDecoder(f).Decode(&d); err != nil {
		return nil, fmt.Errorf("decode drafts: %w", err)
	}
	return d.Drafts, nil
}

// Load decodes data from r.
func Load(r io.Reader) (Data, error) {
	var d Data
	if err := json.NewDecoder(r).Decode(&d); err != nil {
		return Data{}, fmt.Errorf("decode seed data: %w", err)
	}
	return d, nil
}

// Options control how data is inserted.
type Options struct {
	// Shift is added to every timestamp, e.g. to move the mock's
	// LastUpdated to the current time so "today" is not empty.
	Shift time.Duration
	// Reset deletes all existing content first; without it, seeding a
	// database that already has groups fails.
	Reset bool
}

// Run inserts data in a single transaction.
func Run(ctx context.Context, pool *pgxpool.Pool, d Data, opts Options) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if opts.Reset {
			if _, err := tx.Exec(ctx, `TRUNCATE tracked_groups, posts, media, verified_links,
				bot_accounts, worker_heartbeats, automation_runs, search_queries, keyword_clicks, post_views RESTART IDENTITY CASCADE`); err != nil {
				return fmt.Errorf("reset: %w", err)
			}
		}
		q := sqlc.New(tx)
		shift := func(t time.Time) time.Time { return t.Add(opts.Shift) }
		lastCrawled := shift(d.LastUpdated)

		groupIDs := make(map[string]string, len(d.Groups))
		for _, g := range d.Groups {
			groupIDs[g.Name] = g.ID
			if err := q.SeedGroup(ctx, sqlc.SeedGroupParams{
				ID: g.ID, Name: g.Name, Url: g.URL, Logo: g.Logo, Members: int32(g.Members), LastCrawledAt: &lastCrawled,
			}); err != nil {
				return fmt.Errorf("group %s: %w", g.ID, err)
			}
		}

		for _, p := range d.Posts {
			media := make([]DraftMedia, len(p.Media))
			for i, m := range p.Media {
				media[i] = DraftMedia{MediaItem: m, Redaction: "blurred"}
			}
			if err := insertPost(ctx, q, groupIDs, Draft{Detail: p, State: "published", Media: media}, shift); err != nil {
				return fmt.Errorf("post %s: %w", p.ID, err)
			}
		}
		for _, p := range d.Drafts {
			if err := insertPost(ctx, q, groupIDs, p, shift); err != nil {
				return fmt.Errorf("draft %s: %w", p.ID, err)
			}
		}
		if d.Operations != nil {
			if err := insertOperations(ctx, q, *d.Operations, lastCrawled); err != nil {
				return fmt.Errorf("operations: %w", err)
			}
		}
		// The keywords of the seeded published posts
		return keyword.Refresh(ctx, q)
	})
}

func insertOperations(ctx context.Context, q *sqlc.Queries, o Operations, now time.Time) error {
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	for _, b := range o.Bots {
		var used *time.Time
		if b.UsedMinutesAgo != nil {
			t := ago(*b.UsedMinutesAgo)
			used = &t
		}
		if err := q.SeedBot(ctx, sqlc.SeedBotParams{
			Label: b.Label, SecretRef: b.SecretRef, Status: sqlc.BotStatus(b.Status), StatusMessage: b.StatusMessage, LastUsedAt: used,
			Account: b.Account,
		}); err != nil {
			return fmt.Errorf("bot %s: %w", b.Label, err)
		}
		for _, group := range b.Channels {
			if err := q.SeedChannelBot(ctx, sqlc.SeedChannelBotParams{BotLabel: b.Label, GroupID: group}); err != nil {
				return fmt.Errorf("bot %s, channel %s: %w", b.Label, group, err)
			}
		}
	}
	for _, w := range o.Workers {
		if err := q.SeedWorker(ctx, sqlc.SeedWorkerParams{
			WorkerID: w.ID, Kind: w.Kind, Version: w.Version, StartedAt: ago(w.StartedMinutesAgo), LastSeenAt: ago(w.SeenMinutesAgo),
		}); err != nil {
			return fmt.Errorf("worker %s: %w", w.ID, err)
		}
	}
	for i, r := range o.Runs {
		started := ago(r.MinutesAgo)
		finished := started.Add(time.Duration(r.Seconds) * time.Second)
		if err := q.SeedRun(ctx, sqlc.SeedRunParams{
			Kind: r.Kind, Status: r.Status, GroupID: r.Group, PostID: r.PostID, BotLabel: r.Bot, Items: int32(r.Items),
			Message: r.Message, StartedAt: started, FinishedAt: &finished,
		}); err != nil {
			return fmt.Errorf("run %d: %w", i, err)
		}
	}
	for _, s := range o.Searches {
		if err := q.SeedSearch(ctx, sqlc.SeedSearchParams{Query: s.Query, SearchedAt: now, Count: int32(s.Count)}); err != nil {
			return fmt.Errorf("search %q: %w", s.Query, err)
		}
	}
	return nil
}

func insertPost(ctx context.Context, q *sqlc.Queries, groupIDs map[string]string, p Draft, shift func(time.Time) time.Time) error {
	groupID, ok := groupIDs[p.Source.Group]
	if !ok {
		return fmt.Errorf("unknown group %q", p.Source.Group)
	}
	hash := sha256.Sum256([]byte(p.Content))

	var subjectName, subjectKind *string
	if p.Subject != nil {
		subjectName, subjectKind = &p.Subject.Name, &p.Subject.Kind
	}
	// The moment the post went up, as the mock gives it: the public list sorts and
	// filters by it, so seeding a different one would make the contract tests disagree
	// with the mock they are captured from.
	var publishedAt *time.Time
	if p.State == "published" {
		t := shift(p.PublishedAt)
		if p.PublishedAt.IsZero() {
			t = shift(p.Archive.FirstCrawledAt)
		}
		publishedAt = &t
	}
	if err := q.SeedPost(ctx, sqlc.SeedPostParams{
		ID:             p.ID,
		GroupID:        groupID,
		ExternalID:     p.Archive.ExternalID,
		Url:            p.Source.URL,
		State:          sqlc.PostState(p.State),
		PostedAt:       shift(p.PostedAt),
		SubjectName:    subjectName,
		SubjectKind:    subjectKind,
		Location:       p.Location,
		Summary:        p.Summary,
		Content:        p.Content,
		ContentHash:    hex.EncodeToString(hash[:]),
		Tags:           p.Tags,
		Categories:     p.Categories,
		VerifyStatus:   p.Status,
		AiSummary:      p.AISummary.Text,
		SearchFolded:   textmatch.Fold(post.SearchText(p.Post)),
		PublishedAt:    publishedAt,
		FirstCrawledAt: shift(p.Archive.FirstCrawledAt),
		LastCrawledAt:  shift(p.Archive.LastUpdatedAt),
		OriginalExists: p.Archive.OriginalExists,
		Author:         p.Author,
	}); err != nil {
		return err
	}

	for i, m := range p.Media {
		var poster *string
		if m.Poster != "" {
			poster = &m.Poster
		}
		if err := q.SeedMedia(ctx, sqlc.SeedMediaParams{
			PostID: p.ID, ID: m.ID, Position: int32(i), Type: m.Type, Src: m.Src, Poster: poster,
			Width: int32(m.Width), Height: int32(m.Height), Redaction: m.Redaction,
		}); err != nil {
			return fmt.Errorf("media %s: %w", m.ID, err)
		}
	}

	for i, l := range p.VerifiedLinks {
		if err := q.SeedVerifiedLink(ctx, sqlc.SeedVerifiedLinkParams{
			PostID: p.ID, Position: int32(i), Title: l.Title, Publisher: l.Publisher, Url: l.URL,
			PublishedAt: shift(l.PublishedAt),
		}); err != nil {
			return fmt.Errorf("verified link %d: %w", i, err)
		}
	}
	return nil
}
