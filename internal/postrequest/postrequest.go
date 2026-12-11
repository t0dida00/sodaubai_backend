// Package postrequest handles the posts the public suggests ("Đề xuất vụ
// việc"): a link to a post somewhere, with an optional note, name and email,
// sent from the public site and handled by an editor in the admin ("Request
// posts"). Handling one is only marking it done or dismissed: an editor who
// takes it up creates the post the ordinary way (a manual post).
package postrequest

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/post"
)

// Patience is how long an open request waits for an editor before the system
// dismisses it.
const Patience = 24 * time.Hour

// Retention is how long a handled request (done or dismissed, by an editor or
// the system) is kept before it is deleted.
const Retention = 90 * 24 * time.Hour

// PageSize is how many requests a page of the admin list has.
const PageSize = 20

// MaxBulk is the most requests one decision may cover.
const MaxBulk = 100

// Spam protection of the public form, on top of the API's per-client rate
// limit (a few a minute):
//
//   - PerClientPerDay: the most suggestions one visitor may send in 24 hours;
//   - MaxOpen: past this many open requests, new ones are refused until
//     editors (or the 24-hour dismissal) catch up, so a flood from many
//     addresses cannot grow the table without bound;
//   - a link already waiting is not stored twice;
//   - a hidden field (Website) no person fills: a form that has it is a bot's,
//     and is answered as if it had been stored;
//   - the editors are told at most once an hour, however many arrive.
const (
	PerClientPerDay = 10
	MaxOpen         = 500
)

// Messages for the public form (Vietnamese).
const (
	msgDailyLimit = "Bạn đã gửi nhiều đề xuất trong hôm nay, vui lòng thử lại vào ngày mai"
	msgTooMany    = "Đang có quá nhiều đề xuất chờ xử lý, vui lòng thử lại sau"
)

// Statuses a request can have.
var Statuses = []string{"open", "done", "dismissed"}

// Input is a suggestion as sent from the public site.
type Input struct {
	URL   string `json:"url"`
	Note  string `json:"note"`
	Name  string `json:"name"`
	Email string `json:"email"`
	// Website is the form's hidden trap: empty from a person, filled by a bot.
	Website string `json:"website"`
}

// Request is a suggestion as listed in the admin. A request handled by the
// system (dismissed after Patience) has HandledAt but no HandledBy.
type Request struct {
	ID        int64      `json:"id"`
	URL       string     `json:"url"`
	Note      string     `json:"note"`
	Name      string     `json:"name"`
	Email     string     `json:"email"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"createdAt"`
	HandledAt *time.Time `json:"handledAt"`
	HandledBy string     `json:"handledBy"`
	// ExpiresAt is when an open request is dismissed by the system; nil once handled.
	ExpiresAt *time.Time `json:"expiresAt"`
	// CheckState is how the background read of this link is going: "" when none was
	// asked for, "queued" while it waits for the worker, "running" while it is read.
	CheckState string `json:"checkState"`
	// CheckedAt is when the last read ended; nil when none has.
	CheckedAt *time.Time `json:"checkedAt"`
	// CheckError is what the last read said when it failed; "" when it worked.
	CheckError string `json:"checkError"`
	// PostID is the draft the last read made; "" when it made none.
	PostID string `json:"postId"`
}

// List is the body of GET /admin/post-requests.
type List struct {
	Items    []Request `json:"items"`
	Total    int       `json:"total"`
	Page     int       `json:"page"`
	PageSize int       `json:"pageSize"`
	// Counts has every status.
	Counts map[string]int `json:"counts"`
	// Checkable is how many open requests "Check all" would read: those not
	// waiting, being read, or read once. It counts every page, not this one.
	Checkable int `json:"checkable"`
}

// CheckInput is the body of a "Check" or "Check all": the crawler account the
// editor chose to read with. 0 means they chose none, which a Threads link
// does not need.
type CheckInput struct {
	BotID int64 `json:"botId"`
}

// Decision is an editor's decision on some requests.
type Decision struct {
	IDs    []int64 `json:"ids"`
	Status string  `json:"status"`
}

// Service stores and lists the requests.
type Service struct {
	pool   *pgxpool.Pool
	notify *notify.Service
	now    func() time.Time

	// sent remembers, in memory only, when each visitor sent their suggestions of the last 24 hours.
	mu   sync.Mutex
	sent map[string][]time.Time

	// wake tells the check worker that an editor asked for a read (CheckLoop).
	wake chan struct{}

	// readable judges a link before it is queued, so one nothing can read is
	// refused at the press. nil when the crawler is off: then nothing is judged.
	readable Readable
}

// UseReader tells the service which links can be read, so a press on a link
// nothing can read is refused at once instead of taking a worker's turn.
func (s *Service) UseReader(r Readable) { s.readable = r }

// NewService creates a Service; notifier may be nil.
func NewService(pool *pgxpool.Pool, notifier *notify.Service) *Service {
	return &Service{pool: pool, notify: notifier, now: time.Now, sent: map[string][]time.Time{}, wake: make(chan struct{}, 1)}
}

// allow counts one suggestion by client within its daily limit; false when
// the limit is reached. An unknown client ("": the frontend speaking for
// every visitor) is not counted.
func (s *Service) allow(client string) bool {
	if client == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cutoff := now.Add(-24 * time.Hour)
	if len(s.sent) > 50_000 { // forget the visitors of past days
		for k, times := range s.sent {
			if times[len(times)-1].Before(cutoff) {
				delete(s.sent, k)
			}
		}
	}
	recent := s.sent[client][:0]
	for _, t := range s.sent[client] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	if len(recent) >= PerClientPerDay {
		s.sent[client] = recent
		return false
	}
	s.sent[client] = append(recent, now)
	return true
}

func atMost(s string, n int) bool { return utf8.RuneCountInString(s) <= n }

func (in *Input) normalize() error {
	in.URL, in.Note = strings.TrimSpace(in.URL), strings.TrimSpace(in.Note)
	in.Name, in.Email = strings.TrimSpace(in.Name), strings.TrimSpace(in.Email)
	u, err := url.Parse(in.URL)
	switch {
	case in.URL == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || !atMost(in.URL, 2000):
		return httpx.Invalid("Vui lòng dán đường link tới bài viết (bắt đầu bằng https://)")
	case !atMost(in.Note, 2000):
		return httpx.Invalid("Ghi chú tối đa 2000 ký tự")
	case !atMost(in.Name, 120):
		return httpx.Invalid("Tên tối đa 120 ký tự")
	case in.Email != "" && (!atMost(in.Email, 200) || !isEmail(in.Email)):
		return httpx.Invalid("Email không hợp lệ")
	case httpx.AnyHasCode(in.URL, in.Note, in.Name):
		return httpx.Invalid(httpx.MsgCode)
	}
	return nil
}

// isEmail accepts a bare address (no display name), as typed in a form.
func isEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && a.Name == ""
}

// Create stores a suggestion from client (the visitor's address, "" when
// unknown) and tells the editors, at most once an hour (never the link or the
// sender). A bot's form (Website filled) and a link already waiting are
// answered like a stored one, with id 0 or the waiting request's id.
func (s *Service) Create(ctx context.Context, client string, in Input) (int64, error) {
	if strings.TrimSpace(in.Website) != "" {
		return 0, nil
	}
	if err := in.normalize(); err != nil {
		return 0, err
	}
	if !s.allow(client) {
		return 0, &httpx.Problem{Status: http.StatusTooManyRequests, Message: msgDailyLimit}
	}
	q := sqlc.New(s.pool)
	if id, err := q.FindOpenPostRequest(ctx, in.URL); err == nil {
		return id, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	open, err := q.CountOpenPostRequests(ctx)
	if err != nil {
		return 0, err
	}
	if open >= MaxOpen {
		return 0, &httpx.Problem{Status: http.StatusTooManyRequests, Message: msgTooMany}
	}
	id, err := q.CreatePostRequest(ctx, sqlc.CreatePostRequestParams{Url: in.URL, Note: in.Note, Name: in.Name, Email: in.Email})
	if err != nil {
		return 0, err
	}
	hour := post.InVietnam(s.now()).Format("2006010215")
	s.notify.Once(ctx, "post-requests:"+hour, "📮 New post suggestions are waiting.", "/admin/requests")
	return id, nil
}

// List returns one page of the requests in a status ("" or "all": every status).
func (s *Service) List(ctx context.Context, status string, page int) (List, error) {
	var filter *string
	switch {
	case status == "" || status == "all":
	case slices.Contains(Statuses, status):
		filter = &status
	default:
		return List{}, httpx.Invalid("Invalid status")
	}
	q := sqlc.New(s.pool)
	counts := map[string]int{"open": 0, "done": 0, "dismissed": 0}
	countRows, err := q.CountPostRequestsByStatus(ctx)
	if err != nil {
		return List{}, err
	}
	all := 0
	for _, c := range countRows {
		counts[c.Status] = int(c.Count)
		all += int(c.Count)
	}
	total := all
	if filter != nil {
		total = counts[status]
	}
	// An out-of-range page shows the last one
	last := max(1, (total+PageSize-1)/PageSize)
	page = min(max(page, 1), last)
	rows, err := q.ListPostRequests(ctx, sqlc.ListPostRequestsParams{Status: filter, MaxItems: PageSize, Skip: int32((page - 1) * PageSize)})
	if err != nil {
		return List{}, err
	}
	items := make([]Request, len(rows))
	for i, r := range rows {
		items[i] = Request{
			ID: r.ID, URL: r.Url, Note: r.Note, Name: r.Name, Email: r.Email, Status: r.Status,
			CreatedAt: post.InVietnam(r.CreatedAt), HandledBy: r.HandledByName,
		}
		if r.HandledAt != nil {
			at := post.InVietnam(*r.HandledAt)
			items[i].HandledAt = &at
		}
		if r.Status == "open" {
			at := post.InVietnam(r.CreatedAt.Add(Patience))
			items[i].ExpiresAt = &at
		}
		// How the background read is going, so the admin can follow it as it follows a crawl.
		switch {
		case r.CheckStartedAt != nil:
			items[i].CheckState = "running"
		case r.CheckRequestedAt != nil:
			items[i].CheckState = "queued"
		}
		if r.CheckedAt != nil {
			at := post.InVietnam(*r.CheckedAt)
			items[i].CheckedAt = &at
		}
		if r.CheckError != nil {
			items[i].CheckError = *r.CheckError
		}
		if r.PostID != nil {
			items[i].PostID = *r.PostID
		}
	}
	// What "Check all" would read, over every page, so the button promises exactly
	// what pressing it does: the same candidates, narrowed the same way.
	checkable, err := s.checkable(ctx)
	if err != nil {
		return List{}, err
	}
	return List{Items: items, Total: total, Page: page, PageSize: PageSize, Counts: counts, Checkable: len(checkable)}, nil
}

// checkable is the open requests nobody has read whose links something can
// actually read. "Check all" and its count both go through it, so the number
// on the button is the number it queues.
func (s *Service) checkable(ctx context.Context) ([]int64, error) {
	rows, err := sqlc.New(s.pool).ListCheckablePostRequests(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		if s.readable != nil && s.readable.CheckReadable(ctx, r.Url) != nil {
			continue
		}
		ids = append(ids, r.ID)
	}
	return ids, nil
}

// Decide gives some requests a status (done, dismissed, or open again) and
// returns how many there were.
func (s *Service) Decide(ctx context.Context, editor auth.Editor, d Decision) (int64, error) {
	if !slices.Contains(Statuses, d.Status) {
		return 0, httpx.Invalid("Invalid status")
	}
	if len(d.IDs) == 0 || len(d.IDs) > MaxBulk {
		return 0, httpx.Invalid("Choose between 1 and %d requests", MaxBulk)
	}
	n, err := sqlc.New(s.pool).SetPostRequestStatus(ctx, sqlc.SetPostRequestStatusParams{Status: d.Status, EditorID: editor.ID, Ids: d.IDs})
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, httpx.NotFound("Request not found")
	}
	return n, nil
}

// DismissStale dismisses the open requests sent more than Patience before now.
func (s *Service) DismissStale(ctx context.Context, now time.Time) (int64, error) {
	return sqlc.New(s.pool).DismissStalePostRequests(ctx, sqlc.DismissStalePostRequestsParams{Now: &now, Before: now.Add(-Patience)})
}

// Purge deletes the requests handled more than Retention before now.
func (s *Service) Purge(ctx context.Context, now time.Time) (int64, error) {
	before := now.Add(-Retention)
	return sqlc.New(s.pool).PurgePostRequests(ctx, &before)
}

// PurgeLoop dismisses the stale requests and purges the old handled ones, on
// start and then every interval until ctx is done.
func PurgeLoop(ctx context.Context, svc *Service, every time.Duration, logger *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := svc.DismissStale(ctx, time.Now()); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "dismiss stale post requests", "err", err)
		} else if n > 0 {
			logger.InfoContext(ctx, "dismissed stale post requests", "rows", n)
		}
		if n, err := svc.Purge(ctx, time.Now()); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "purge post requests", "err", err)
		} else if n > 0 {
			logger.InfoContext(ctx, "purged post requests", "rows", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Register mounts the public form's route and the admin routes:
//
//	POST /post-requests                   {url, note, name, email} → 201 {id}
//	GET  /admin/post-requests?status&page → List
//	POST /admin/post-requests/status      {ids, status}           → {changed}
//	POST /admin/post-requests/check       {botId}                 → {queued}
//	POST /admin/post-requests/{id}/check  {botId}                 → 202 {queued}
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	protect := func(fn http.HandlerFunc) http.HandlerFunc { return authSvc.Require(logger, fn) }

	r.Handle(http.MethodPost, "/post-requests", func(w http.ResponseWriter, req *http.Request) {
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		id, err := svc.Create(req.Context(), httpx.ClientIP(req), in)
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusCreated, map[string]int64{"id": id})
	})
	r.Handle(http.MethodGet, "/admin/post-requests", protect(func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		list, err := svc.List(req.Context(), q.Get("status"), page)
		httpx.Respond(w, req, logger, list, err)
	}))
	r.Handle(http.MethodPost, "/admin/post-requests/status", protect(func(w http.ResponseWriter, req *http.Request) {
		var d Decision
		if !httpx.DecodeJSON(w, req, &d) {
			return
		}
		n, err := svc.Decide(req.Context(), auth.EditorFrom(req.Context()), d)
		httpx.Respond(w, req, logger, map[string]int64{"changed": n}, err)
	}))
	// "Check all": records a read for every open request not read yet, and answers at once.
	// Registered before the {id} route so "check" is never read as an id.
	r.Handle(http.MethodPost, "/admin/post-requests/check", protect(func(w http.ResponseWriter, req *http.Request) {
		var in CheckInput
		if req.ContentLength > 0 && !httpx.DecodeJSON(w, req, &in) {
			return
		}
		n, err := svc.RequestChecks(req.Context(), in.BotID)
		httpx.Respond(w, req, logger, map[string]int64{"queued": n}, err)
	}))
	// "Check": the read is only recorded here and answered at once; a worker reads the
	// link in the background and the admin follows it, the way it follows a crawl.
	r.Handle(http.MethodPost, "/admin/post-requests/{id}/check", protect(func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(req.PathValue("id"), 10, 64)
		if err != nil {
			httpx.Error(w, http.StatusNotFound, msgNotFound)
			return
		}
		var in CheckInput
		if req.ContentLength > 0 && !httpx.DecodeJSON(w, req, &in) {
			return
		}
		if err := svc.RequestCheck(req.Context(), id, in.BotID); err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, map[string]bool{"queued": true})
	}))
}
