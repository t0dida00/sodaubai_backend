package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"dramadar-backend/internal/httpx"
)

// User-facing messages.
const (
	msgInvalidCredentials = "Wrong email or password"
	msgTooManyAttempts    = "Too many failed sign-ins, please try again in a few minutes"
	msgUnauthenticated    = "Please sign in to continue"
)

type ctxKey struct{}

// EditorFrom returns the editor attached by Require. It panics if the route
// is not protected, which is a programming error.
func EditorFrom(ctx context.Context) Editor {
	e, ok := ctx.Value(ctxKey{}).(Editor)
	if !ok {
		panic("auth.EditorFrom used on a route not wrapped by Require")
	}
	return e
}

// bearerToken extracts the token of an "Authorization: Bearer <token>" header.
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if token, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(token)
	}
	return ""
}

// Require wraps a handler so it only runs for a logged-in editor (401 otherwise).
func (s *Service) Require(logger *slog.Logger, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		editor, err := s.Authenticate(r.Context(), bearerToken(r))
		switch {
		case errors.Is(err, ErrUnauthenticated):
			httpx.Error(w, http.StatusUnauthorized, msgUnauthenticated)
			return
		case err != nil:
			httpx.InternalError(w, r, logger, err)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, editor)))
	}
}

// Register mounts the session routes on r:
//
//	POST /admin/login   {email, password} → Session
//	POST /admin/logout  (authenticated)   → 204
//	GET  /admin/me      (authenticated)   → Editor
func Register(r *httpx.Router, s *Service, logger *slog.Logger) {
	r.Handle(http.MethodPost, "/admin/login", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if !httpx.DecodeJSON(w, req, &body) {
			return
		}
		session, err := s.Login(req.Context(), httpx.ClientIP(req), body.Email, body.Password)
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			httpx.Error(w, http.StatusUnauthorized, msgInvalidCredentials)
		case errors.Is(err, ErrTooManyAttempts):
			httpx.Error(w, http.StatusTooManyRequests, msgTooManyAttempts)
		case err != nil:
			httpx.InternalError(w, req, logger, err)
		default:
			logger.InfoContext(req.Context(), "editor logged in", "editor_id", session.Editor.ID)
			httpx.JSON(w, http.StatusOK, session)
		}
	})

	r.Handle(http.MethodPost, "/admin/logout", s.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		if err := s.Logout(req.Context(), bearerToken(req)); err != nil {
			httpx.InternalError(w, req, logger, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	r.Handle(http.MethodGet, "/admin/me", s.Require(logger, func(w http.ResponseWriter, req *http.Request) {
		httpx.JSON(w, http.StatusOK, EditorFrom(req.Context()))
	}))
}
