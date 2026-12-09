package mediastore

import (
	"errors"
	"log/slog"
	"net/http"
	"os"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
)

const msgNotFound = "Không tìm thấy tệp"

// Register mounts GET /media/{key}: a stored image or video. Nothing is
// mounted when svc is nil (no media store configured).
//
// The route is public, like the posts. A file is only served while a post
// that was not taken down points at it; a draft's file can only be reached by
// someone who was given its random name.
func Register(r *httpx.Router, svc *Service, logger *slog.Logger) {
	if svc == nil {
		return
	}
	r.Handle(http.MethodGet, "/media/{key}", func(w http.ResponseWriter, req *http.Request) {
		key := req.PathValue("key")
		if !ValidKey(key) {
			httpx.Error(w, http.StatusNotFound, msgNotFound)
			return
		}
		ok, err := sqlc.New(svc.pool).IsStoredMediaServable(req.Context(), key)
		if err != nil {
			httpx.InternalError(w, req, logger, err)
			return
		}
		if !ok {
			httpx.Error(w, http.StatusNotFound, msgNotFound)
			return
		}
		f, modified, err := svc.store.Open(req.Context(), key)
		if errors.Is(err, os.ErrNotExist) {
			httpx.Error(w, http.StatusNotFound, msgNotFound)
			return
		}
		if err != nil {
			httpx.InternalError(w, req, logger, err)
			return
		}
		defer f.Close()
		// Short: a post that is taken down must stop showing soon
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// The type comes from the extension given when the file was stored; ranges work for video
		http.ServeContent(w, req, key, modified, f)
	})
}
