// Package httpx holds HTTP building blocks shared by every feature:
// the Router, JSON responses and middleware. It knows nothing about the domain.
package httpx

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// JSON writes body as JSON with the given status.
func JSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// ErrorBody is the error contract read by the UI (lib/api.ts reads body.error).
type ErrorBody struct {
	Error string `json:"error"`
}

// Error writes an error using the { "error": "<message>" } contract.
// Messages are shown to end users, so they are in Vietnamese.
func Error(w http.ResponseWriter, status int, message string) {
	JSON(w, status, ErrorBody{Error: message})
}

// InternalError logs err with the request and answers a generic 500, so
// internal details never reach the client.
func InternalError(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	logger.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	Error(w, http.StatusInternalServerError, MsgInternal)
}

// User-facing messages for errors raised by the HTTP layer itself.
const (
	MsgNotFound         = "Không tìm thấy đường dẫn"
	MsgMethodNotAllowed = "Phương thức không được hỗ trợ"
	MsgInternal         = "Đã có lỗi xảy ra, vui lòng thử lại sau"
)
