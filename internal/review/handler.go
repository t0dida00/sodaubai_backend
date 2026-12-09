package review

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/httpx"
)

// User-facing messages.
const (
	msgNotFound     = "Post not found"
	msgInvalidState = "Invalid state"
)

// stateLabels names states in transition errors.
var stateLabels = map[string]string{
	StateDraft: "Pending review", StatePublished: "Published", StateRejected: "Rejected", StateRemoved: "Revoked",
}

// Register mounts the editorial routes on r; every route requires a logged-in editor:
//
//	GET  /admin/posts?state=draft&page=1  → ListResponse
//	POST /admin/posts                     NewPost → Post (a manual draft)
//	GET  /admin/posts/{id}                → Post
//	PUT  /admin/posts/{id}                Update → Post
//	POST /admin/posts/{id}/state          {state, reason?, note?} → Post (reason required to take down)
//	PUT  /admin/posts/{id}/links          [LinkInput] → Post
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	h := &handler{svc: svc, logger: logger}
	protect := func(fn http.HandlerFunc) http.HandlerFunc { return authSvc.Require(logger, fn) }

	r.Handle(http.MethodGet, "/admin/posts", protect(h.list))
	r.Handle(http.MethodPost, "/admin/posts", protect(h.create))
	r.Handle(http.MethodGet, "/admin/posts/{id}", protect(h.get))
	r.Handle(http.MethodPut, "/admin/posts/{id}", protect(h.update))
	r.Handle(http.MethodPost, "/admin/posts/{id}/state", protect(h.setState))
	r.Handle(http.MethodPut, "/admin/posts/{id}/links", protect(h.setLinks))
}

type handler struct {
	svc    *Service
	logger *slog.Logger
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		state = StateDraft
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		page = 1
	}
	query := r.URL.Query()
	res, err := h.svc.List(r.Context(), state, page, Filter{
		Relevance: query.Get("relevance"), GroupID: query.Get("group"), Origin: query.Get("origin"),
		Title: query.Get("title"),
	})
	h.respond(w, r, res, err)
}

func (h *handler) create(w http.ResponseWriter, r *http.Request) {
	var in NewPost
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	p, err := h.svc.Create(r.Context(), auth.EditorFrom(r.Context()), in)
	h.respond(w, r, p, err)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	p, err := h.svc.Get(r.Context(), r.PathValue("id"))
	h.respond(w, r, p, err)
}

func (h *handler) update(w http.ResponseWriter, r *http.Request) {
	var u Update
	if !httpx.DecodeJSON(w, r, &u) {
		return
	}
	p, err := h.svc.Update(r.Context(), auth.EditorFrom(r.Context()), r.PathValue("id"), u)
	h.respond(w, r, p, err)
}

func (h *handler) setState(w http.ResponseWriter, r *http.Request) {
	var body struct {
		State string `json:"state"`
		// Reason and Note: why, when the post is taken down.
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	if !httpx.DecodeJSON(w, r, &body) {
		return
	}
	p, err := h.svc.SetState(r.Context(), auth.EditorFrom(r.Context()), r.PathValue("id"), body.State, Removal{Reason: body.Reason, Note: body.Note})
	h.respond(w, r, p, err)
}

func (h *handler) setLinks(w http.ResponseWriter, r *http.Request) {
	var links []LinkInput
	if !httpx.DecodeJSON(w, r, &links) {
		return
	}
	p, err := h.svc.SetLinks(r.Context(), auth.EditorFrom(r.Context()), r.PathValue("id"), links)
	h.respond(w, r, p, err)
}

// respond writes body, or the error response matching err.
func (h *handler) respond(w http.ResponseWriter, r *http.Request, body any, err error) {
	var validation *ValidationError
	var transition *TransitionError
	switch {
	case err == nil:
		httpx.JSON(w, http.StatusOK, body)
	case errors.Is(err, ErrNotFound):
		httpx.Error(w, http.StatusNotFound, msgNotFound)
	case errors.Is(err, ErrInvalidState):
		httpx.Error(w, http.StatusBadRequest, msgInvalidState)
	case errors.Is(err, ErrInvalidFilter):
		httpx.Error(w, http.StatusBadRequest, "Invalid filter")
	case errors.As(err, &validation):
		httpx.Error(w, http.StatusUnprocessableEntity, validation.Message)
	case errors.As(err, &transition):
		httpx.Error(w, http.StatusConflict, fmt.Sprintf("Cannot move the post from \"%s\" to \"%s\"",
			stateLabels[transition.From], stateLabels[transition.To]))
	default:
		httpx.InternalError(w, r, h.logger, err)
	}
}
