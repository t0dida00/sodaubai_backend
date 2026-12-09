// Package dashboard serves the admin overview: post and channel counts, crawler
// account and worker health, the next posts to review, and what is hot (topics
// and tags of recent posts, most searched keywords).
package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/automation"
	"dramadar-backend/internal/bot"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/postview"
	"dramadar-backend/internal/review"
	"dramadar-backend/internal/setting"
)

// Period is the window of the "hot" lists and of publishedInPeriod.
const Period = 7 * 24 * time.Hour

// TrendDays is the number of days in the activity chart, today included.
const TrendDays = 14

// Sizes of the lists.
const (
	queueSize = 5
	hotSize   = 8
)

// Overview is the body of GET /admin/dashboard.
type Overview struct {
	PeriodDays int `json:"periodDays"`
	// Posts counts every post by state, plus the total.
	Posts             map[string]int `json:"posts"`
	PublishedInPeriod int            `json:"publishedInPeriod"`
	Channels          ChannelCounts  `json:"channels"`
	// Bots counts crawler accounts by status.
	Bots              map[string]int   `json:"bots"`
	Workers           WorkerCounts     `json:"workers"`
	AutomationEnabled bool             `json:"automationEnabled"`
	ReviewQueue       []review.Summary `json:"reviewQueue"`
	// ExpiringDrafts counts, by label, the crawled drafts the system will
	// reject within review.ExpiringWithin unless an editor acts on them.
	ExpiringDrafts map[string]int `json:"expiringDrafts"`
	HotTopics      []Count        `json:"hotTopics"`
	HotTags        []Count        `json:"hotTags"`
	// HotKeywords are the subjects (first name only) of the posts viewed the
	// most in the period (post page views; it used to be the searches typed).
	HotKeywords []postview.Keyword `json:"hotKeywords"`
	// Trend has one entry per day (Vietnam time), oldest first, today last.
	Trend []Day `json:"trend"`
}

// Day is the activity of one day in Vietnam time.
type Day struct {
	// Date is the day as yyyy-mm-dd.
	Date string `json:"date"`
	// NewPosts entered the queue (were first crawled, or typed in) that day.
	NewPosts  int `json:"newPosts"`
	Published int `json:"published"`
	Searches  int `json:"searches"`
	// Views of the public post pages that day.
	Views int `json:"views"`
}

// ChannelCounts are the tracked groups, active and all.
type ChannelCounts struct {
	Active int `json:"active"`
	Total  int `json:"total"`
}

// WorkerCounts are the background processes, alive and all known.
type WorkerCounts struct {
	Online int `json:"online"`
	Total  int `json:"total"`
}

// Count is a topic (category value) or tag and its number of posts.
type Count struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// Deps are the services the overview reads from.
type Deps struct {
	Pool       *pgxpool.Pool
	Review     *review.Service
	Bots       *bot.Service
	Automation *automation.Service
	Views      *postview.Service
	Settings   *setting.Service
	Now        func() time.Time
}

// Service builds the overview.
type Service struct {
	d Deps
	q *sqlc.Queries
}

// NewService creates a Service.
func NewService(d Deps) *Service {
	return &Service{d: d, q: sqlc.New(d.Pool)}
}

// Overview gathers every block of the dashboard.
func (s *Service) Overview(ctx context.Context) (Overview, error) {
	since := s.d.Now().Add(-Period)
	o := Overview{PeriodDays: int(Period / (24 * time.Hour))}

	queue, err := s.d.Review.List(ctx, review.StateDraft, 1, review.Filter{})
	if err != nil {
		return o, err
	}
	o.Posts = queue.Counts
	total := 0
	for _, n := range queue.Counts {
		total += n
	}
	o.Posts["total"] = total
	o.ReviewQueue = queue.Items[:min(queueSize, len(queue.Items))]
	// Real time, like the job that rejects them (Now may be pinned for the mock data)
	if o.ExpiringDrafts, err = s.d.Review.ExpiringDrafts(ctx, time.Now()); err != nil {
		return o, err
	}

	n, err := s.q.CountPublishedSince(ctx, since)
	if err != nil {
		return o, err
	}
	o.PublishedInPeriod = int(n)

	channels, err := s.q.CountChannels(ctx)
	if err != nil {
		return o, err
	}
	o.Channels = ChannelCounts{Active: int(channels.Active), Total: int(channels.Total)}

	if o.Bots, err = s.d.Bots.StatusCounts(ctx); err != nil {
		return o, err
	}

	workers, err := s.d.Automation.Workers(ctx)
	if err != nil {
		return o, err
	}
	o.Workers.Total = len(workers)
	for _, w := range workers {
		if w.Online {
			o.Workers.Online++
		}
	}

	settings, err := s.d.Settings.Get(ctx)
	if err != nil {
		return o, err
	}
	o.AutomationEnabled = settings.AutomationEnabled

	topics, err := s.q.HotCategories(ctx, sqlc.HotCategoriesParams{Since: since, MaxItems: hotSize})
	if err != nil {
		return o, err
	}
	o.HotTopics = make([]Count, len(topics))
	for i, t := range topics {
		o.HotTopics[i] = Count{Value: t.Category, Count: int(t.Count)}
	}

	tags, err := s.q.HotTags(ctx, sqlc.HotTagsParams{Since: since, MaxItems: hotSize})
	if err != nil {
		return o, err
	}
	o.HotTags = make([]Count, len(tags))
	for i, t := range tags {
		o.HotTags[i] = Count{Value: t.Tag, Count: int(t.Count)}
	}

	if o.HotKeywords, err = s.d.Views.Top(ctx, since, hotSize); err != nil {
		return o, err
	}

	days, err := s.q.DailyActivity(ctx, sqlc.DailyActivityParams{Until: s.d.Now(), Days: TrendDays})
	if err != nil {
		return o, err
	}
	o.Trend = make([]Day, len(days))
	for i, d := range days {
		o.Trend[i] = Day{
			Date:      d.Day.Time.Format(time.DateOnly),
			NewPosts:  int(d.NewPosts),
			Published: int(d.Published),
			Searches:  int(d.Searches),
			Views:     int(d.Views),
		}
	}
	return o, nil
}

// Register mounts GET /admin/dashboard → Overview (editors only).
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	r.Handle(http.MethodGet, "/admin/dashboard", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		o, err := svc.Overview(req.Context())
		httpx.Respond(w, req, logger, o, err)
	}))
}
