// Package health exposes the liveness endpoint used by load balancers and
// orchestrators.
package health

import (
	"net/http"

	"dramadar-backend/internal/httpx"
)

// Path is the route of the health check, relative to the API prefix.
const Path = "/health"

// Register mounts the health routes on r.
func Register(r *httpx.Router) {
	r.Handle(http.MethodGet, Path, handle)
}

// Response is the body of a successful health check.
type Response struct {
	Status string `json:"status"`
}

func handle(w http.ResponseWriter, _ *http.Request) {
	httpx.JSON(w, http.StatusOK, Response{Status: "ok"})
}
