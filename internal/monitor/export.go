package monitor

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/csvx"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
)

// ExportLimit is the most entries a CSV export holds (the newest ones).
const ExportLimit = 10000

// SystemActor names the system in the activity export (Editor "").
const SystemActor = "System"

// CrawlColumns are the columns of the crawl log's CSV file, named for people
// (the Monitor's words: Read = today's posts read, New = stored as drafts).
var CrawlColumns = []string{"Started", "Finished", "Status", "Channel", "Channel link", "Bot", "Read", "New", "Duration (s)", "Message"}

// ActivityColumns are the columns of the activity log's CSV file.
var ActivityColumns = []string{"Time", "Log", "Status", "Editor", "Action", "Post ID", "Post title", "Target", "Details"}

// ExportCrawls returns the crawls matching the filters, newest first (ExportLimit at most).
func (s *Service) ExportCrawls(ctx context.Context, status, groupID string, rng Range) ([]Crawl, error) {
	if status != "" && !slices.Contains(CrawlStatuses, status) {
		return nil, httpx.Invalid("Invalid status")
	}
	rows, err := s.q.ListCrawlLogs(ctx, sqlc.ListCrawlLogsParams{
		StaleBefore: s.now().Add(-StaleRun), Status: optional(status), GroupID: optional(groupID),
		FromAt: rng.From, BeforeAt: rng.Before, MaxItems: ExportLimit,
	})
	if err != nil {
		return nil, err
	}
	return crawlsOf(rows), nil
}

// ExportActivity returns the actions matching the filters, newest first (ExportLimit at most).
func (s *Service) ExportActivity(ctx context.Context, category, kind string, rng Range) ([]Activity, error) {
	if category != "" && !slices.Contains(Categories, category) {
		return nil, httpx.Invalid("Invalid log category")
	}
	if kind != "" && !slices.Contains(Kinds[category], kind) {
		return nil, httpx.Invalid("Invalid status for this log")
	}
	rows, err := s.q.ListActivity(ctx, sqlc.ListActivityParams{
		Category: optional(category), Kind: optional(kind), FromAt: rng.From, BeforeAt: rng.Before, MaxItems: ExportLimit,
	})
	if err != nil {
		return nil, err
	}
	return activitiesOf(rows), nil
}

// CrawlRecords turns crawls into CSV rows (CrawlColumns), times in Vietnam time.
func CrawlRecords(items []Crawl) [][]string {
	out := make([][]string, len(items))
	for i, c := range items {
		var channel, channelURL, bot, finished, duration, message string
		if c.Channel != nil {
			channel, channelURL = c.Channel.Name, c.Channel.URL
		}
		if c.Bot != nil {
			bot = c.Bot.Label
		}
		if c.FinishedAt != nil {
			finished = c.FinishedAt.Format(time.RFC3339)
		}
		if c.DurationSeconds != nil {
			duration = strconv.Itoa(*c.DurationSeconds)
		}
		if c.Message != nil {
			message = *c.Message
		}
		out[i] = []string{
			c.StartedAt.Format(time.RFC3339), finished, c.Status, channel, channelURL, bot,
			strconv.Itoa(c.Found), strconv.Itoa(c.New), duration, message,
		}
	}
	return out
}

// ActivityRecords turns actions into CSV rows (ActivityColumns), times in Vietnam time.
func ActivityRecords(items []Activity) [][]string {
	out := make([][]string, len(items))
	for i, a := range items {
		editor := a.Editor
		if editor == "" {
			editor = SystemActor
		}
		var postID, title string
		if a.Post != nil {
			postID, title = a.Post.ID, a.Post.Title
		}
		out[i] = []string{
			a.At.Format(time.RFC3339), a.Category, a.Kind, editor, a.Action, postID, title, a.Target, string(a.Details),
		}
	}
	return out
}

// logSections name the activity logs' files like the Monitor's sections ("" is every log).
var logSections = map[string]string{"": "ActivityLog", "posts": "PostLog", "takedowns": "RevokeLog", "settings": "SettingsLog"}

func registerExport(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	r.Handle(http.MethodGet, "/admin/monitor/crawls/export", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		rng, err := ParseRange(q.Get("from"), q.Get("to"))
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		items, err := svc.ExportCrawls(req.Context(), q.Get("status"), q.Get("group"), rng)
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		csvx.Write(w, req, logger, csvx.FileName("CrawlLog", post.InVietnam(svc.now())), CrawlColumns, CrawlRecords(items))
	}))
	r.Handle(http.MethodGet, "/admin/monitor/activity/export", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		rng, err := ParseRange(q.Get("from"), q.Get("to"))
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		category := q.Get("category")
		items, err := svc.ExportActivity(req.Context(), category, q.Get("status"), rng)
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		csvx.Write(w, req, logger, csvx.FileName(logSections[category], post.InVietnam(svc.now())), ActivityColumns, ActivityRecords(items))
	}))
}
