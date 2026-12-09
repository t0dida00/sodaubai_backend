package httpx

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
)

// Problem is an error a service returns when the request itself is at fault
// (invalid input, unknown id, conflict). Its Message is in Vietnamese and is
// shown to the user as is.
type Problem struct {
	Status  int
	Message string
}

func (p *Problem) Error() string { return fmt.Sprintf("%d: %s", p.Status, p.Message) }

// Invalid is a 422 Problem with a formatted message.
func Invalid(format string, args ...any) error {
	return &Problem{Status: http.StatusUnprocessableEntity, Message: fmt.Sprintf(format, args...)}
}

// NotFound is a 404 Problem.
func NotFound(message string) error {
	return &Problem{Status: http.StatusNotFound, Message: message}
}

// Conflict is a 409 Problem.
func Conflict(message string) error {
	return &Problem{Status: http.StatusConflict, Message: message}
}

// Respond writes body (200), the Problem err carries, or a logged 500.
func Respond(w http.ResponseWriter, r *http.Request, logger *slog.Logger, body any, err error) {
	var p *Problem
	switch {
	case err == nil:
		JSON(w, http.StatusOK, body)
	case errors.As(err, &p):
		Error(w, p.Status, p.Message)
	default:
		InternalError(w, r, logger, err)
	}
}
