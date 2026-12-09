// Package monitor serves the admin's Monitor: the crawl log (every crawl of a
// channel: when, by which account, how many posts it read and stored, how it
// ended, and each channel's last crawl) and the activity log (what editors
// and the system did to posts, takedown requests and settings, from the audit
// log). It only reads.
package monitor

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
)

// PageSize is the number of entries per page of a log, unless the request
// asks for another size (MaxPageSize at most).
const (
	PageSize    = 30
	MaxPageSize = 100
)

// StaleRun: a crawl still marked running after this long was cut short (the
// crawler stopped mid-crawl) and reads as "interrupted".
const StaleRun = 10 * time.Minute

// Crawl statuses a log can be filtered on.
var CrawlStatuses = []string{"running", "succeeded", "failed", "interrupted"}

// Activity categories: actions on posts, takedown requests handled, and
// settings with channels, accounts and news sites.
var Categories = []string{"posts", "takedowns", "settings"}

// Ref names a channel.
type Ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// BotRef names a crawler account.
type BotRef struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

// Crawl is one crawl of a channel.
type Crawl struct {
	ID int64 `json:"id"`
	// Status is running, succeeded, failed or interrupted.
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	// DurationSeconds is nil while running.
	DurationSeconds *int `json:"durationSeconds"`
	// Channel and Bot are nil when they were deleted since.
	Channel *Ref    `json:"channel"`
	Bot     *BotRef `json:"bot"`
	// Found is the number of today's posts read in the feed; New how many of them were stored as drafts.
	Found int `json:"found"`
	New   int `json:"new"`
	// Message says why a crawl failed.
	Message *string `json:"message"`
}

// LastCrawl is the outcome of a channel's most recent crawl.
type LastCrawl struct {
	Status    string    `json:"status"`
	StartedAt time.Time `json:"startedAt"`
	Found     int       `json:"found"`
	New       int       `json:"new"`
	Message   *string   `json:"message"`
}

// ChannelCrawls is a channel with its account and last crawl.
type ChannelCrawls struct {
	Ref
	Active bool `json:"active"`
	// Bot is nil when no account is assigned; BotStatus is then "".
	Bot       *BotRef `json:"bot"`
	BotStatus string  `json:"botStatus"`
	// LastCrawledAt is the last successful crawl; LastCrawl the last attempt, whatever its outcome.
	LastCrawledAt *time.Time `json:"lastCrawledAt"`
	LastCrawl     *LastCrawl `json:"lastCrawl"`
}

// CrawlLog is one page of crawls, with every channel's last crawl.
type CrawlLog struct {
	Items    []Crawl         `json:"items"`
	Total    int             `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"pageSize"`
	Channels []ChannelCrawls `json:"channels"`
}

// PostRef is the post an action was on.
type PostRef struct {
	ID string `json:"id"`
	// Title and State are "" when the post was deleted since.
	Title string `json:"title"`
	State string `json:"state"`
}

// Activity is one action of an editor, or of the system (Editor "").
type Activity struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	Editor   string    `json:"editor"`
	Category string    `json:"category"`
	// Action and Details are those of the post history (create, update, state,
	// links, takedown) or settings, channel.create, channel.update, bot.create,
	// bot.update, news_source.create, news_source.update.
	Action  string          `json:"action"`
	Details json.RawMessage `json:"details"`
	// Kind is what the action did, the "status" its log is filtered by (Kinds).
	Kind string `json:"kind"`
	// Post is nil for an action not on a post.
	Post *PostRef `json:"post"`
	// Target names the channel, account or news site of a settings action; "" otherwise.
	Target string `json:"target"`
}

// ActivityLog is one page of actions, with the number of actions in each category.
type ActivityLog struct {
	Items    []Activity     `json:"items"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
	Counts   map[string]int `json:"counts"`
}

// Service reads the logs.
type Service struct {
	q   *sqlc.Queries
	now func() time.Time
}

// NewService creates a Service.
func NewService(pool *pgxpool.Pool, now func() time.Time) *Service {
	return &Service{q: sqlc.New(pool), now: now}
}

// Crawls returns one page of the crawl log, filtered by status and channel ("" for all).
func (s *Service) Crawls(ctx context.Context, status, groupID string, page int) (CrawlLog, error) {
	return s.CrawlsPage(ctx, status, groupID, page, PageSize, Range{})
}

// Range bounds a log by time: From inclusive, Before exclusive; nil is open.
type Range struct{ From, Before *time.Time }

// ParseRange reads a range of calendar days in Vietnam time ("2026-12-01" to
// "2026-12-08", both included); "" leaves that end open.
func ParseRange(from, to string) (Range, error) {
	day := func(v string) (*time.Time, error) {
		if v == "" {
			return nil, nil
		}
		t, err := time.ParseInLocation(time.DateOnly, v, post.InVietnam(time.Now()).Location())
		if err != nil {
			return nil, httpx.Invalid("Invalid date: use YYYY-MM-DD")
		}
		return &t, nil
	}
	start, err := day(from)
	if err != nil {
		return Range{}, err
	}
	end, err := day(to)
	if err != nil {
		return Range{}, err
	}
	if start != nil && end != nil && end.Before(*start) {
		return Range{}, httpx.Invalid("The end date is before the start date")
	}
	r := Range{From: start}
	if end != nil {
		next := end.AddDate(0, 0, 1) // the whole last day
		r.Before = &next
	}
	return r, nil
}

// CrawlsPage is Crawls with pages of size entries (1 to MaxPageSize).
func (s *Service) CrawlsPage(ctx context.Context, status, groupID string, page, size int, rng Range) (CrawlLog, error) {
	size = sizeOf(size)
	if status != "" && !slices.Contains(CrawlStatuses, status) {
		return CrawlLog{}, httpx.Invalid("Invalid status")
	}
	staleBefore := s.now().Add(-StaleRun)
	total, err := s.q.CountCrawlLogs(ctx, sqlc.CountCrawlLogsParams{
		Status: optional(status), StaleBefore: staleBefore, GroupID: optional(groupID), FromAt: rng.From, BeforeAt: rng.Before,
	})
	if err != nil {
		return CrawlLog{}, err
	}
	page = clampPage(page, int(total), size)
	rows, err := s.q.ListCrawlLogs(ctx, sqlc.ListCrawlLogsParams{
		StaleBefore: staleBefore, Status: optional(status), GroupID: optional(groupID),
		FromAt: rng.From, BeforeAt: rng.Before,
		MaxItems: int32(size), Skip: int32((page - 1) * size),
	})
	if err != nil {
		return CrawlLog{}, err
	}
	items := crawlsOf(rows)

	channelRows, err := s.q.ListChannelLastCrawls(ctx, staleBefore)
	if err != nil {
		return CrawlLog{}, err
	}
	channels := make([]ChannelCrawls, len(channelRows))
	for i, r := range channelRows {
		c := ChannelCrawls{Ref: Ref{ID: r.ID, Name: r.Name, URL: r.Url}, Active: r.Active, LastCrawledAt: inVietnam(r.LastCrawledAt)}
		if r.BotID != nil && r.BotLabel != nil {
			c.Bot = &BotRef{ID: *r.BotID, Label: *r.BotLabel}
		}
		if r.BotStatus != nil {
			c.BotStatus = string(*r.BotStatus)
		}
		if r.LastStatus != nil && r.LastStartedAt != nil {
			c.LastCrawl = &LastCrawl{
				Status: *r.LastStatus, StartedAt: post.InVietnam(*r.LastStartedAt),
				Found: int(deref(r.LastFound)), New: int(deref(r.LastNew)), Message: r.LastMessage,
			}
		}
		channels[i] = c
	}
	return CrawlLog{Items: items, Total: int(total), Page: page, PageSize: size, Channels: channels}, nil
}

// Kinds are the kinds of action of each category: what a log's "status"
// filter offers (see ListActivity).
var Kinds = map[string][]string{
	"posts":     {"created", "edited", "published", "rejected", "removed", "draft"},
	"takedowns": {"done", "dismissed", "open"},
	"settings":  {"settings", "channel", "bot", "news_source"},
}

// Activity returns one page of the activity log in a category ("" for all).
func (s *Service) Activity(ctx context.Context, category string, page int) (ActivityLog, error) {
	return s.ActivityPage(ctx, category, "", page, PageSize, Range{})
}

// ActivityPage is Activity with pages of size entries (1 to MaxPageSize), only
// the actions of one kind ("" for all; one of the category's Kinds).
func (s *Service) ActivityPage(ctx context.Context, category, kind string, page, size int, rng Range) (ActivityLog, error) {
	size = sizeOf(size)
	if category != "" && !slices.Contains(Categories, category) {
		return ActivityLog{}, httpx.Invalid("Invalid log category")
	}
	if kind != "" && !slices.Contains(Kinds[category], kind) {
		return ActivityLog{}, httpx.Invalid("Invalid status for this log")
	}
	countRows, err := s.q.CountActivityByCategory(ctx)
	if err != nil {
		return ActivityLog{}, err
	}
	counts := make(map[string]int, len(Categories))
	for _, c := range Categories {
		counts[c] = 0
	}
	all := 0
	for _, r := range countRows {
		counts[r.Category] = int(r.Count)
		all += int(r.Count)
	}
	total := all
	if category != "" {
		total = counts[category]
	}
	// Counts stay per category over all time; the total follows the status and the date range
	if kind != "" || rng.From != nil || rng.Before != nil {
		n, err := s.q.CountActivity(ctx, sqlc.CountActivityParams{Category: optional(category), Kind: optional(kind), FromAt: rng.From, BeforeAt: rng.Before})
		if err != nil {
			return ActivityLog{}, err
		}
		total = int(n)
	}
	page = clampPage(page, total, size)
	rows, err := s.q.ListActivity(ctx, sqlc.ListActivityParams{
		Category: optional(category), Kind: optional(kind), FromAt: rng.From, BeforeAt: rng.Before,
		MaxItems: int32(size), Skip: int32((page - 1) * size),
	})
	if err != nil {
		return ActivityLog{}, err
	}
	return ActivityLog{Items: activitiesOf(rows), Total: total, Page: page, PageSize: size, Counts: counts}, nil
}

func crawlsOf(rows []sqlc.ListCrawlLogsRow) []Crawl {
	items := make([]Crawl, len(rows))
	for i, r := range rows {
		c := Crawl{
			ID: r.ID, Status: r.Status, StartedAt: post.InVietnam(r.StartedAt), FinishedAt: inVietnam(r.FinishedAt),
			Found: int(r.Found), New: int(r.Items), Message: r.Message,
		}
		if r.FinishedAt != nil {
			d := int(r.FinishedAt.Sub(r.StartedAt).Round(time.Second).Seconds())
			c.DurationSeconds = &d
		}
		if r.GroupID != nil && r.GroupName != nil && r.GroupUrl != nil {
			c.Channel = &Ref{ID: *r.GroupID, Name: *r.GroupName, URL: *r.GroupUrl}
		}
		if r.BotID != nil && r.BotLabel != nil {
			c.Bot = &BotRef{ID: *r.BotID, Label: *r.BotLabel}
		}
		items[i] = c
	}
	return items
}

func activitiesOf(rows []sqlc.ListActivityRow) []Activity {
	items := make([]Activity, len(rows))
	for i, r := range rows {
		a := Activity{
			ID: r.ID, At: post.InVietnam(r.CreatedAt), Editor: r.EditorName, Category: r.Category, Kind: r.Kind,
			Action: r.Action, Details: json.RawMessage(r.Details), Target: r.Target,
		}
		if len(a.Details) == 0 {
			a.Details = json.RawMessage("{}")
		}
		if r.PostID != nil {
			a.Post = &PostRef{ID: *r.PostID, Title: r.PostTitle, State: r.PostState}
		}
		items[i] = a
	}
	return items
}

// Register mounts the Monitor routes on r (editors only):
//
//	GET /admin/monitor/crawls?status&group&from&to&page&pageSize    → CrawlLog
//	GET /admin/monitor/activity?category&status&from&to&page&pageSize → ActivityLog
//
// from and to are calendar days (YYYY-MM-DD, Vietnam time), both included.
//
// pageSize is PageSize when absent (the page shows the newest entries; the
// "all logs" view loads larger pages as it scrolls).
//
// Both logs can also be downloaded as a CSV file, with the same filters and
// without pages (ExportLimit entries at most, newest first; see export.go):
//
//	GET /admin/monitor/crawls/export?status&group&from&to
//	GET /admin/monitor/activity/export?category&status&from&to
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	registerExport(r, svc, authSvc, logger)
	r.Handle(http.MethodGet, "/admin/monitor/crawls", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		rng, err := ParseRange(q.Get("from"), q.Get("to"))
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		log, err := svc.CrawlsPage(req.Context(), q.Get("status"), q.Get("group"), pageOf(q.Get("page")), sizeParam(q.Get("pageSize")), rng)
		httpx.Respond(w, req, logger, log, err)
	}))
	r.Handle(http.MethodGet, "/admin/monitor/activity", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		rng, err := ParseRange(q.Get("from"), q.Get("to"))
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		log, err := svc.ActivityPage(req.Context(), q.Get("category"), q.Get("status"), pageOf(q.Get("page")), sizeParam(q.Get("pageSize")), rng)
		httpx.Respond(w, req, logger, log, err)
	}))
}

func pageOf(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil {
		return 1
	}
	return n
}

// clampPage keeps page within [1, page count].
func clampPage(page, total, size int) int {
	pages := max(1, (total+size-1)/size)
	return min(max(page, 1), pages)
}

// sizeOf keeps a page size within [1, MaxPageSize].
func sizeOf(size int) int { return min(max(size, 1), MaxPageSize) }

// sizeParam reads ?pageSize; PageSize when absent or not a number.
func sizeParam(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil {
		return PageSize
	}
	return n
}

func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func inVietnam(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := post.InVietnam(*t)
	return &v
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
