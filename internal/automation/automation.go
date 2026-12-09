// Package automation reports on the background processes (crawler, analyzer,
// media worker): whether they are alive, what they did recently and whether
// automation is paused. The workers write through Recorder; the admin UI reads
// GET /admin/automation.
package automation

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/setting"
)

// OnlineWindow: a worker whose last heartbeat is older than this is offline.
const OnlineWindow = 2 * time.Minute

// RecentRuns is the number of runs listed.
const RecentRuns = 30

// Kinds of work, in display order.
var Kinds = []string{"crawl", "analyze", "media"}

// Worker is one background process.
type Worker struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Version    string    `json:"version"`
	StartedAt  time.Time `json:"startedAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	Online     bool      `json:"online"`
}

// Stats counts the runs of one kind of work.
type Stats struct {
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Running   int `json:"running"`
	Skipped   int `json:"skipped"`
	// Items handled by the successful runs: posts fetched, drafts created, media blurred.
	Items int `json:"items"`
}

// Run is one unit of work.
type Run struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`
	Status     string     `json:"status"`
	Group      *string    `json:"group"`
	PostID     *string    `json:"postId"`
	Bot        *string    `json:"bot"`
	Items      int        `json:"items"`
	Message    *string    `json:"message"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
}

// Overview is the body of GET /admin/automation.
type Overview struct {
	Enabled      bool             `json:"enabled"`
	CrawlEnabled bool             `json:"crawlEnabled"`
	Model        string           `json:"model"`
	Workers      []Worker         `json:"workers"`
	Last24h      map[string]Stats `json:"last24h"`
	Runs         []Run            `json:"runs"`
}

// Service builds the overview.
type Service struct {
	q        *sqlc.Queries
	settings *setting.Service
	now      func() time.Time
}

// NewService creates a Service.
func NewService(conn sqlc.DBTX, settings *setting.Service, now func() time.Time) *Service {
	return &Service{q: sqlc.New(conn), settings: settings, now: now}
}

// Workers returns every known worker with its liveness.
func (s *Service) Workers(ctx context.Context) ([]Worker, error) {
	rows, err := s.q.ListWorkers(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]Worker, len(rows))
	for i, r := range rows {
		out[i] = Worker{
			ID: r.WorkerID, Kind: r.Kind, Version: r.Version, StartedAt: post.InVietnam(r.StartedAt),
			LastSeenAt: post.InVietnam(r.LastSeenAt), Online: now.Sub(r.LastSeenAt) <= OnlineWindow,
		}
	}
	return out, nil
}

// Overview returns the settings, workers, last-24h stats and recent runs.
func (s *Service) Overview(ctx context.Context) (Overview, error) {
	settings, err := s.settings.Get(ctx)
	if err != nil {
		return Overview{}, err
	}
	workers, err := s.Workers(ctx)
	if err != nil {
		return Overview{}, err
	}

	stats := make(map[string]Stats, len(Kinds))
	for _, k := range Kinds {
		stats[k] = Stats{}
	}
	statRows, err := s.q.RunStatsSince(ctx, s.now().Add(-24*time.Hour))
	if err != nil {
		return Overview{}, err
	}
	for _, r := range statRows {
		st := stats[r.Kind]
		switch r.Status {
		case "succeeded":
			st.Succeeded += int(r.Runs)
			st.Items += int(r.Items)
		case "failed":
			st.Failed += int(r.Runs)
		case "running":
			st.Running += int(r.Runs)
		case "skipped":
			st.Skipped += int(r.Runs)
		}
		stats[r.Kind] = st
	}

	runRows, err := s.q.ListRecentRuns(ctx, RecentRuns)
	if err != nil {
		return Overview{}, err
	}
	runs := make([]Run, len(runRows))
	for i, r := range runRows {
		runs[i] = Run{
			ID: r.ID, Kind: r.Kind, Status: r.Status, Group: r.GroupName, PostID: r.PostID, Bot: r.BotLabel,
			Items: int(r.Items), Message: r.Message, StartedAt: post.InVietnam(r.StartedAt),
		}
		if r.FinishedAt != nil {
			t := post.InVietnam(*r.FinishedAt)
			runs[i].FinishedAt = &t
		}
	}

	return Overview{
		Enabled: settings.AutomationEnabled, CrawlEnabled: settings.CrawlEnabled, Model: settings.HFModel,
		Workers: workers, Last24h: stats, Runs: runs,
	}, nil
}

// Recorder is what the workers use to report on themselves.
type Recorder struct {
	q *sqlc.Queries
}

// NewRecorder creates a Recorder.
func NewRecorder(conn sqlc.DBTX) *Recorder {
	return &Recorder{q: sqlc.New(conn)}
}

// Heartbeat marks a worker as alive; call it at least every OnlineWindow/2.
func (r *Recorder) Heartbeat(ctx context.Context, workerID, kind, version string) error {
	return r.q.RecordHeartbeat(ctx, sqlc.RecordHeartbeatParams{WorkerID: workerID, Kind: kind, Version: version})
}

// Start records the start of a run and returns its id.
func (r *Recorder) Start(ctx context.Context, kind string, groupID, postID *string, botID *int64) (int64, error) {
	return r.q.StartRun(ctx, sqlc.StartRunParams{Kind: kind, GroupID: groupID, PostID: postID, BotAccountID: botID})
}

// Finish records the outcome of a run: found is what it read (the posts in
// a feed, for a crawl), items what it stored.
func (r *Recorder) Finish(ctx context.Context, id int64, status string, found, items int, message *string) error {
	return r.q.FinishRun(ctx, sqlc.FinishRunParams{ID: id, Status: status, Found: int32(found), Items: int32(items), Message: message})
}

// Register mounts GET /admin/automation → Overview (editors only).
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	r.Handle(http.MethodGet, "/admin/automation", authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		o, err := svc.Overview(req.Context())
		httpx.Respond(w, req, logger, o, err)
	}))
}
