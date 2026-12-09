// Package analysis runs the AI agents that prepare crawled drafts for the
// editors, in batches (every 15 minutes):
//
//  1. Duplicates: a post whose content repeats an earlier post is marked as
//     its duplicate and removed: rejected at once and left out of the admin
//     lists, then deleted like any rejected post; the earlier one is kept.
//     Once analyzed (step 4), a post is also compared by who and where: the
//     same participant (initials included) in the same place, confirmed by
//     the repost judge, makes it a duplicate too (entities.go).
//  2. Topics: the site's topics the post is about (posts.categories / tags).
//  3. Location: the province or city where it happened (posts.location).
//  4. Participants: the people, shops and organizations involved.
//
// The agents ask an open language model through Hugging Face (internal/hf)
// and get JSON back; whether two look-alike posts tell the same story is
// asked to TypeSafe's Jev (internal/jev) instead when a Jev key is configured. They are told to use only what the post says and to
// leave a field empty when the post gives no information; names the model
// did not take from the post are dropped. Fields an editor already filled
// are never overwritten, and nothing is published or rejected here. Only the
// posts' text is sent to the models.
package analysis

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/classifier"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/setting"
	"dramadar-backend/internal/textmatch"
)

const (
	// Every is how often a batch is analyzed.
	Every = 15 * time.Minute
	// BatchSize is how many posts one pass takes for each step.
	BatchSize = 200
)

// DedupWindow is how far apart two posts may be and still be compared: a
// repost usually follows within a day. It used to be the same calendar day
// (changed 2026-12-10), which never compared a post written at 23:50 with its
// copy posted at 00:20, half an hour later.
const DedupWindow = 24 * time.Hour

// near reports whether two posts are close enough in time to be compared.
func near(a, b time.Time) bool {
	d := a.Sub(b)
	return d < DedupWindow && d > -DedupWindow
}

// Model answers instructions about a content with JSON text (hf.Client; a
// fake in tests).
type Model interface {
	Complete(ctx context.Context, system, user string) (string, error)
}

// Service analyzes the drafts not analyzed yet.
type Service struct {
	pool   *pgxpool.Pool
	model  Model
	logger *slog.Logger
	now    func() time.Time
	// Reposts decides about look-alike posts: the analysis model by default,
	// Jev (JevReposts) when a Jev key is configured.
	Reposts Reposts
}

func NewService(pool *pgxpool.Pool, model Model, logger *slog.Logger) *Service {
	return &Service{pool: pool, model: model, logger: logger, now: time.Now, Reposts: ModelReposts{Model: model, Logger: logger}}
}

// Result counts what a pass did.
type Result struct {
	// Checked posts went through the duplicate check; Duplicates of them repeat another post.
	Checked, Duplicates int
	// Analyzed posts went through the field agents.
	Analyzed int
}

// RunOnce analyzes one batch: first the duplicate check, then the field
// agents on the posts that are not duplicates. It stops at the first failure
// (what is left is taken by a later pass) and does nothing while automation
// is switched off in the settings.
func (s *Service) RunOnce(ctx context.Context) (Result, error) {
	var res Result
	settings, err := setting.NewService(s.pool).Get(ctx)
	if err != nil || !settings.AutomationEnabled {
		return res, err
	}
	q := sqlc.New(s.pool)
	if res.Checked, res.Duplicates, err = s.dedup(ctx, q); err != nil {
		return res, err
	}
	var byEntity int
	res.Analyzed, byEntity, err = s.fields(ctx, q)
	res.Duplicates += byEntity
	return res, err
}

type known struct {
	id, hash string
	at       time.Time // when the post was written
	shingles map[string]struct{}
	content  string
}

// dedup marks each unchecked draft as checked, and as the duplicate of an
// earlier post when it repeats one: at once when the text is (nearly) the
// same, after asking the model when it only looks alike.
func (s *Service) dedup(ctx context.Context, q *sqlc.Queries) (checked, duplicates int, err error) {
	pending, err := q.ListDedupPending(ctx, BatchSize)
	if err != nil || len(pending) == 0 {
		return 0, 0, err
	}
	// Pending posts come oldest first: the pool reaches DedupWindow back from the first one
	rows, err := q.ListDedupPool(ctx, pending[0].PostedAt.Add(-DedupWindow))
	if err != nil {
		return 0, 0, err
	}
	pool := make([]known, len(rows))
	for i, r := range rows {
		pool[i] = known{id: r.ID, hash: r.ContentHash, at: r.PostedAt, content: r.Content, shingles: shingles(r.Content)}
	}

	for _, p := range pending {
		me := known{id: p.ID, hash: p.ContentHash, at: p.PostedAt, content: p.Content, shingles: shingles(p.Content)}
		var recent []known // only the posts written within DedupWindow of it are compared
		for _, k := range pool {
			if near(k.at, me.at) {
				recent = append(recent, k)
			}
		}
		original, err := s.originalOf(ctx, me, recent)
		if err != nil {
			return checked, duplicates, err
		}
		if err := q.MarkDedupChecked(ctx, sqlc.MarkDedupCheckedParams{ID: p.ID, DuplicateOf: original}); err != nil {
			return checked, duplicates, err
		}
		checked++
		if original != nil {
			duplicates++
		} else {
			pool = append(pool, me) // later posts of the batch may repeat this one
		}
	}
	return checked, duplicates, nil
}

// originalOf returns the id of the post that p repeats, or nil.
func (s *Service) originalOf(ctx context.Context, p known, pool []known) (*string, error) {
	type alike struct {
		known
		overlap float64
	}
	var maybe []alike
	for _, k := range pool {
		if k.id == p.id {
			continue
		}
		overlap := Overlap(p.shingles, k.shingles)
		if (p.hash != "" && p.hash == k.hash && len(p.shingles) > 0) || overlap >= SameText {
			return &k.id, nil
		}
		if overlap >= MaybeSame {
			maybe = append(maybe, alike{k, overlap})
		}
	}
	sort.SliceStable(maybe, func(i, j int) bool { return maybe[i].overlap > maybe[j].overlap })
	if len(maybe) > MaxAsked {
		maybe = maybe[:MaxAsked]
	}
	for _, k := range maybe {
		repost, err := s.Reposts.Repost(ctx, k.content, p.content)
		if err != nil {
			return nil, err
		}
		if repost {
			return &k.id, nil
		}
	}
	return nil, nil
}

func cut(text string) string { return classifier.Text("", text) }

// fields runs the topic, location and participant agents on each unique
// draft not analyzed yet: one request per post, each agent with its own
// rules and its own part of the answer.
//
// Once a post has its participants and location, it is compared by who and
// where (sameStory): a repeat found that way is removed like any duplicate.
// It returns how many posts were analyzed and how many of them were found to
// repeat another post that way.
func (s *Service) fields(ctx context.Context, q *sqlc.Queries) (done, duplicates int, err error) {
	posts, err := q.ListAnalysisPending(ctx, BatchSize)
	if err != nil || len(posts) == 0 {
		return 0, 0, err
	}
	// Posts already analyzed that a post of this batch may repeat; the batch's own posts join it as they are done
	rows, err := q.ListEntityPool(ctx, posts[0].PostedAt.Add(-DedupWindow))
	if err != nil {
		return 0, 0, err
	}
	known := make([]entityPost, len(rows))
	for i, r := range rows {
		known[i] = entityPost{id: r.ID, content: r.Content, participants: r.Participants, location: r.Location, at: r.PostedAt}
	}
	for _, p := range posts {
		text := classifier.Text(p.Summary, p.Content)
		answer, err := s.model.Complete(ctx, fieldsPrompt, text)
		if err != nil {
			return done, duplicates, err
		}
		found, err := parseFields(answer, text)
		if err != nil { // nothing usable: the fields stay empty, as when the post says nothing
			s.logger.WarnContext(ctx, "analyze post", "post", p.ID, "err", err)
			found = Fields{Topics: []Topic{}, Participants: []string{}}
		}

		// What an editor (or a manual post) already filled is kept.
		location, categories, tags := p.Location, p.Categories, p.Tags
		if location == "" {
			location = found.Location
		}
		if len(categories) == 0 {
			categories, tags = []string{}, []string{}
			for _, t := range found.Topics {
				categories, tags = append(categories, t.ID), append(tags, t.Label)
			}
		}
		var subject *post.Subject
		if p.SubjectName != nil && p.SubjectKind != nil {
			subject = &post.Subject{Name: *p.SubjectName, Kind: *p.SubjectKind}
		}
		searchText := post.SearchText(post.Post{
			Summary: p.Summary, Location: location, Subject: subject, Tags: tags, Source: post.Source{Group: p.GroupName},
		})
		err = q.SetPostAnalysis(ctx, sqlc.SetPostAnalysisParams{
			ID: p.ID, Location: location, Categories: categories, Tags: tags,
			Participants: found.Participants, SearchFolded: textmatch.Fold(searchText),
		})
		if err != nil {
			return done, duplicates, err
		}
		done++

		me := entityPost{id: p.ID, content: p.Content, participants: found.Participants, location: location, at: p.PostedAt}
		original, err := s.sameStory(ctx, me, known)
		if err != nil {
			return done, duplicates, err
		}
		if original == nil {
			if len(me.participants) > 0 && me.location != "" {
				known = append(known, me)
			}
			continue
		}
		n, err := q.MarkEntityDuplicate(ctx, sqlc.MarkEntityDuplicateParams{ID: p.ID, DuplicateOf: original})
		if err != nil {
			return done, duplicates, err
		}
		if n > 0 {
			duplicates++
		}
	}
	return done, duplicates, nil
}

// entityPost is a post as the who-and-where check sees it.
type entityPost struct {
	id, content  string
	participants []string
	location     string
	at           time.Time
}

// sameStory returns the id of a post within DedupWindow that p repeats by who
// and where: it names someone p names (initials included) and happened in the
// same place, and the repost judge says it tells the same story (a different
// incident with the same people, or a follow-up with news, is not a repeat).
// At most MaxAsked look-alikes are asked about.
func (s *Service) sameStory(ctx context.Context, p entityPost, known []entityPost) (*string, error) {
	if len(p.participants) == 0 || p.location == "" {
		return nil, nil
	}
	asked := 0
	for _, k := range known {
		if k.id == p.id || !near(k.at, p.at) || !sharedName(p.participants, k.participants) || !SamePlace(p.location, k.location) {
			continue
		}
		if asked == MaxAsked {
			break
		}
		asked++
		repost, err := s.Reposts.Repost(ctx, k.content, p.content)
		if err != nil {
			return nil, err
		}
		if repost {
			return &k.id, nil
		}
	}
	return nil, nil
}

// Loop analyzes a batch at once and then every interval, until ctx is done.
// A failed pass is logged; what it left is taken by the next one.
func Loop(ctx context.Context, svc *Service, every time.Duration, logger *slog.Logger) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		res, err := svc.RunOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.ErrorContext(ctx, "analyze posts", "err", err, "checked", res.Checked, "analyzed", res.Analyzed)
		case res.Checked+res.Analyzed > 0:
			logger.InfoContext(ctx, "posts analyzed", "checked", res.Checked, "duplicates", res.Duplicates, "analyzed", res.Analyzed)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
