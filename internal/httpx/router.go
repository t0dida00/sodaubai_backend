package httpx

import "net/http"

// Router registers routes under a shared path prefix (e.g. /api/v1) on top of
// http.ServeMux, so feature packages never repeat the prefix.
type Router struct {
	mux    *http.ServeMux
	prefix string
}

// NewRouter creates a Router whose routes all live under prefix.
func NewRouter(prefix string) *Router {
	return &Router{mux: http.NewServeMux(), prefix: prefix}
}

// Handle registers h for method and path, where path is relative to the
// prefix and may use ServeMux wildcards (e.g. "/posts/{id}").
// GET routes also answer HEAD, as with ServeMux.
func (r *Router) Handle(method, path string, h http.HandlerFunc) {
	r.mux.HandleFunc(method+" "+r.prefix+path, h)
}

// Path returns the full URL path of a route, prefix included.
func (r *Router) Path(path string) string {
	return r.prefix + path
}

// ServeHTTP dispatches the request. When no route matches, ServeMux's
// plain-text 404/405 is replaced by the JSON error contract, keeping the
// Allow header on 405.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	h, pattern := r.mux.Handler(req)
	if pattern != "" {
		r.mux.ServeHTTP(w, req)
		return
	}

	// Run ServeMux's own error handler only to learn its status and Allow header.
	probe := &statusProbe{header: http.Header{}}
	h.ServeHTTP(probe, req)
	if allow := probe.header.Get("Allow"); allow != "" {
		w.Header().Set("Allow", allow)
	}
	if probe.status == http.StatusMethodNotAllowed {
		Error(w, http.StatusMethodNotAllowed, MsgMethodNotAllowed)
		return
	}
	Error(w, http.StatusNotFound, MsgNotFound)
}

// statusProbe is a ResponseWriter that discards the body and records only
// the status and headers.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header         { return p.header }
func (p *statusProbe) Write(b []byte) (int, error) { return len(b), nil }
func (p *statusProbe) WriteHeader(status int)      { p.status = status }
