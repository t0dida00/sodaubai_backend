package post

import (
	"errors"
	"log/slog"
	"net/http"

	"dramadar-backend/internal/httpx"
)

// msgNotFound is shown to the user when a post does not exist.
const msgNotFound = "Không tìm thấy bài đăng"

// Register mounts the public post routes on r.
func Register(r *httpx.Router, svc *Service, logger *slog.Logger) {
	h := &handler{svc: svc, logger: logger}
	r.Handle(http.MethodGet, "/posts", h.list)
	r.Handle(http.MethodGet, "/posts/ids", h.ids)
	r.Handle(http.MethodGet, "/posts/{id}", h.get)
	r.Handle(http.MethodGet, "/posts/{id}/related", h.related)
}

type handler struct {
	svc    *Service
	logger *slog.Logger
}

// list: GET /posts?q&category&range&sort&page — invalid values fall back to defaults.
func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.List(r.Context(), ParseQuery(r.URL.Query()))
	if err != nil {
		httpx.InternalError(w, r, h.logger, err)
		return
	}
	httpx.JSON(w, http.StatusOK, res)
}

// ids: GET /posts/ids — every published post id.
func (h *handler) ids(w http.ResponseWriter, r *http.Request) {
	ids, err := h.svc.IDs(r.Context())
	if err != nil {
		httpx.InternalError(w, r, h.logger, err)
		return
	}
	httpx.JSON(w, http.StatusOK, nonNil(ids))
}

// get: GET /posts/{id} — a post with its details, or 404.
func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	p, err := h.svc.Get(r.Context(), r.PathValue("id"))
	if h.handleError(w, r, err) {
		return
	}
	httpx.JSON(w, http.StatusOK, p)
}

// related: GET /posts/{id}/related — posts shown under a post, or 404.
func (h *handler) related(w http.ResponseWriter, r *http.Request) {
	posts, err := h.svc.Related(r.Context(), r.PathValue("id"))
	if h.handleError(w, r, err) {
		return
	}
	httpx.JSON(w, http.StatusOK, nonNil(posts))
}

// handleError writes the response for err and reports whether there was one.
func (h *handler) handleError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrNotFound):
		httpx.Error(w, http.StatusNotFound, msgNotFound)
	default:
		httpx.InternalError(w, r, h.logger, err)
	}
	return true
}
