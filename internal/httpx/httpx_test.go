package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body ErrorBody
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	return body.Error
}

func newTestRouter() *Router {
	r := NewRouter("/api/v1")
	r.Handle(http.MethodGet, "/things/{id}", func(w http.ResponseWriter, req *http.Request) {
		JSON(w, http.StatusOK, map[string]string{"id": req.PathValue("id")})
	})
	return r
}

func TestRouterServesPrefixedRoute(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/things/42", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"id":"42"`) {
		t.Errorf("body = %s", rec.Body)
	}
}

func TestRouterNotFoundIsJSON(t *testing.T) {
	for _, path := range []string{"/things/42", "/api/v1/unknown"} {
		rec := httptest.NewRecorder()
		newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", path, rec.Code)
		}
		if got := decodeError(t, rec); got != MsgNotFound {
			t.Errorf("%s: error = %q", path, got)
		}
	}
}

func TestRouterMethodNotAllowedIsJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	newTestRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/things/42", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); allow == "" {
		t.Error("missing Allow header")
	}
	if got := decodeError(t, rec); got != MsgMethodNotAllowed {
		t.Errorf("error = %q", got)
	}
}

func TestRecoverReturns500JSON(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	h := Recover(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := decodeError(t, rec); got != MsgInternal {
		t.Errorf("error = %q", got)
	}
	if !strings.Contains(logs.String(), "boom") {
		t.Error("panic was not logged")
	}
}

func TestLoggingSkipsListedPaths(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := Logging(logger, "/quiet")(ok)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/quiet", nil))
	if logs.Len() != 0 {
		t.Errorf("skipped path was logged: %s", logs.String())
	}

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/loud", nil))
	if !strings.Contains(logs.String(), "path=/loud") || !strings.Contains(logs.String(), "status=418") {
		t.Errorf("unexpected log: %s", logs.String())
	}
}

func TestChainOrder(t *testing.T) {
	var order []string
	mw := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), mw("outer"), mw("inner"))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if strings.Join(order, ",") != "outer,inner" {
		t.Errorf("order = %v, want [outer inner]", order)
	}
}

func TestRespondMapsProblems(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	for _, tc := range []struct {
		err    error
		status int
		body   string
	}{
		{nil, 200, `{"ok":true}`},
		{Invalid("Tên tối đa %d ký tự", 80), 422, `{"error":"Tên tối đa 80 ký tự"}`},
		{fmt.Errorf("wrapped: %w", NotFound("Không tìm thấy kênh")), 404, `{"error":"Không tìm thấy kênh"}`},
		{errors.New("db down"), 500, `{"error":"` + MsgInternal + `"}`},
	} {
		rec := httptest.NewRecorder()
		Respond(rec, httptest.NewRequest("GET", "/", nil), logger, map[string]bool{"ok": true}, tc.err)
		if rec.Code != tc.status || strings.TrimSpace(rec.Body.String()) != tc.body {
			t.Errorf("err %v: got %d %s, want %d %s", tc.err, rec.Code, rec.Body.String(), tc.status, tc.body)
		}
	}
}
