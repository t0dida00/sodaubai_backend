// Package takedown handles requests to take a published post down: sent from
// the post's public page by someone it names (or their representative), and
// handled by an editor in the admin. Taking the post down itself is the
// ordinary state change (package review).
package takedown

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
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

// Retention is how long a handled request (done or dismissed) is kept before
// it is deleted.
const Retention = 90 * 24 * time.Hour

// Relations a requester can have to the post.
var relations = []string{"named", "representative", "other"}

// Input is a request as sent from the public page.
type Input struct {
	PostID   string `json:"postId"`
	Name     string `json:"name"`
	Contact  string `json:"contact"`
	Relation string `json:"relation"`
	Reason   string `json:"reason"`
}

// Request is a request as listed in the admin.
type Request struct {
	ID int64 `json:"id"`
	// PostID is "" when the post was deleted since.
	PostID    string `json:"postId"`
	PostTitle string `json:"postTitle"`
	// PostState is the post's current state ("" when deleted).
	PostState string `json:"postState"`
	Name      string `json:"name"`
	Contact   string `json:"contact"`
	Relation  string `json:"relation"`
	Reason    string `json:"reason"`
	Status    string `json:"status"`
	Note      string `json:"note"`
	// Source is "form" (the public form) or "email" (entered by an editor).
	Source    string     `json:"source"`
	CreatedAt time.Time  `json:"createdAt"`
	HandledAt *time.Time `json:"handledAt"`
	HandledBy string     `json:"handledBy"`
}

// List is the body of GET /admin/takedown-requests.
type List struct {
	Items []Request `json:"items"`
	// Counts has every status.
	Counts map[string]int `json:"counts"`
}

// Update is an editor's decision on a request.
type Update struct {
	Status string `json:"status"`
	Note   string `json:"note"`
}

// Service stores and lists the requests.
type Service struct {
	pool   *pgxpool.Pool
	notify *notify.Service
}

// NewService creates a Service; notifier may be nil.
func NewService(pool *pgxpool.Pool, notifier *notify.Service) *Service {
	return &Service{pool: pool, notify: notifier}
}

func textBetween(s string, lo, hi int) bool {
	n := utf8.RuneCountInString(s)
	return n >= lo && n <= hi
}

func (in *Input) normalize() error {
	in.Name, in.Contact, in.Reason = strings.TrimSpace(in.Name), strings.TrimSpace(in.Contact), strings.TrimSpace(in.Reason)
	switch {
	case !textBetween(in.Name, 1, 120):
		return httpx.Invalid("Vui lòng nhập họ tên (tối đa 120 ký tự)")
	case !textBetween(in.Contact, 5, 200):
		return httpx.Invalid("Vui lòng nhập email hoặc số điện thoại để chúng tôi liên hệ lại")
	case !contains(relations, in.Relation):
		return httpx.Invalid("Vui lòng chọn quan hệ của bạn với bài viết")
	case !textBetween(in.Reason, 10, 2000):
		return httpx.Invalid("Vui lòng cho biết lý do (từ 10 đến 2000 ký tự)")
	case httpx.AnyHasCode(in.Name, in.Contact, in.Reason):
		return httpx.Invalid(httpx.MsgCode)
	}
	return nil
}

// shortTitle keeps a post's title on one line, at most 90 characters, for a notification.
func shortTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	if utf8.RuneCountInString(title) > 90 {
		return strings.TrimSpace(string([]rune(title)[:89])) + "…"
	}
	return title
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Create stores a request about a published post and tells the editors.
func (s *Service) Create(ctx context.Context, in Input) (int64, error) {
	if err := in.normalize(); err != nil {
		return 0, err
	}
	q := sqlc.New(s.pool)
	title, err := q.GetPublishedTitle(ctx, in.PostID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, httpx.NotFound("Không tìm thấy bài đăng")
	}
	if err != nil {
		return 0, err
	}
	id, err := q.CreateTakedown(ctx, sqlc.CreateTakedownParams{
		PostID: &in.PostID, PostTitle: title, Name: in.Name, Contact: in.Contact, Relation: in.Relation, Reason: in.Reason,
	})
	if err != nil {
		return 0, err
	}
	s.notify.Once(ctx, fmt.Sprintf("takedown:%d", id),
		fmt.Sprintf("🛑 New revoke request for “%s”.", shortTitle(title)), "/admin/takedowns")
	return id, nil
}

// List returns the requests in a status ("" or "all": every status).
func (s *Service) List(ctx context.Context, status string) (List, error) {
	var filter *string
	switch {
	case status == "" || status == "all":
	case contains([]string{"open", "done", "dismissed"}, status):
		filter = &status
	default:
		return List{}, httpx.Invalid("Invalid status")
	}
	q := sqlc.New(s.pool)
	rows, err := q.ListTakedowns(ctx, filter)
	if err != nil {
		return List{}, err
	}
	items := make([]Request, len(rows))
	for i, r := range rows {
		items[i] = Request{
			ID: r.ID, PostTitle: r.PostTitle, PostState: r.PostState, Name: r.Name, Contact: r.Contact,
			Relation: r.Relation, Reason: r.Reason, Status: r.Status, Note: r.Note,
			CreatedAt: post.InVietnam(r.CreatedAt), HandledBy: r.HandledByName,
		}
		if r.PostID != nil {
			items[i].PostID = *r.PostID
		}
		if r.HandledAt != nil {
			at := post.InVietnam(*r.HandledAt)
			items[i].HandledAt = &at
		}
	}
	counts := map[string]int{"open": 0, "done": 0, "dismissed": 0}
	countRows, err := q.CountTakedownsByStatus(ctx)
	if err != nil {
		return List{}, err
	}
	for _, c := range countRows {
		counts[c.Status] = int(c.Count)
	}
	return List{Items: items, Counts: counts}, nil
}

// SetStatus records an editor's decision: done, dismissed, or open again.
func (s *Service) SetStatus(ctx context.Context, editor auth.Editor, id int64, u Update) error {
	u.Note = strings.TrimSpace(u.Note)
	if !contains([]string{"open", "done", "dismissed"}, u.Status) {
		return httpx.Invalid("Invalid status")
	}
	if utf8.RuneCountInString(u.Note) > 1000 {
		return httpx.Invalid("The note can have at most 1000 characters")
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		postID, err := q.SetTakedownStatus(ctx, sqlc.SetTakedownStatusParams{ID: id, Status: u.Status, Note: u.Note, EditorID: editor.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.NotFound("Request not found")
		}
		if err != nil || postID == nil {
			return err
		}
		// The post's history says a request about it was handled
		details, _ := json.Marshal(map[string]string{"status": u.Status})
		return q.InsertAudit(ctx, sqlc.InsertAuditParams{EditorID: &editor.ID, Action: "takedown", PostID: postID, Details: details})
	})
}

// Purge deletes the requests handled more than Retention before now.
func (s *Service) Purge(ctx context.Context, now time.Time) (int64, error) {
	return sqlc.New(s.pool).PurgeTakedowns(ctx, ptr(now.Add(-Retention)))
}

// PurgeLoop purges on start and then every interval until ctx is done.
func PurgeLoop(ctx context.Context, svc *Service, every time.Duration, logger *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := svc.Purge(ctx, time.Now()); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "purge takedown requests", "err", err)
		} else if n > 0 {
			logger.InfoContext(ctx, "purged takedown requests", "rows", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func ptr[T any](v T) *T { return &v }

// Register mounts the public form's route and the admin routes.
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	protect := func(fn http.HandlerFunc) http.HandlerFunc { return authSvc.Require(logger, fn) }

	r.Handle(http.MethodPost, "/takedown-requests", func(w http.ResponseWriter, req *http.Request) {
		var in Input
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		id, err := svc.Create(req.Context(), in)
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusCreated, map[string]int64{"id": id})
	})
	r.Handle(http.MethodGet, "/admin/takedown-requests", protect(func(w http.ResponseWriter, req *http.Request) {
		list, err := svc.List(req.Context(), req.URL.Query().Get("status"))
		httpx.Respond(w, req, logger, list, err)
	}))
	r.Handle(http.MethodPost, "/admin/takedown-requests/{id}", protect(func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(req.PathValue("id"), 10, 64)
		if err != nil {
			httpx.Error(w, http.StatusNotFound, "Request not found")
			return
		}
		var u Update
		if !httpx.DecodeJSON(w, req, &u) {
			return
		}
		err = svc.SetStatus(req.Context(), auth.EditorFrom(req.Context()), id, u)
		httpx.Respond(w, req, logger, map[string]bool{"ok": true}, err)
	}))
}
