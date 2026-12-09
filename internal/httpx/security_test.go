package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// seen answers 200 with the client the handler saw.
var seen = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Seen-Client", ClientIP(r))
})

func call(h http.Handler, remote string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/posts", nil)
	req.RemoteAddr = remote
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestGateWithToken(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	h := Gate(token, "/api/v1/health")(seen)

	for name, headers := range map[string]map[string]string{
		"no token":    nil,
		"wrong token": {HeaderInternalToken: token + "x"},
	} {
		if rec := call(h, "203.0.113.9:4000", headers); rec.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, rec.Code)
		}
	}
	// The frontend names the visitor; a call naming nobody (or a bad address) is the frontend's own: unknown client.
	rec := call(h, "10.0.0.2:4000", map[string]string{HeaderInternalToken: token, HeaderClientIP: "198.51.100.7"})
	if rec.Code != http.StatusOK || rec.Header().Get("X-Seen-Client") != "198.51.100.7" {
		t.Errorf("with token: %d, client %q", rec.Code, rec.Header().Get("X-Seen-Client"))
	}
	rec = call(h, "10.0.0.2:4000", map[string]string{HeaderInternalToken: token, HeaderClientIP: "not an ip"})
	if got := rec.Header().Get("X-Seen-Client"); rec.Code != http.StatusOK || got != "" {
		t.Errorf("bad client header: %d, client %q", rec.Code, got)
	}
	// The health check stays open.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("health: status %d", rec.Code)
	}
}

func TestGateWithoutTokenIgnoresClientHeaders(t *testing.T) {
	h := Gate("")(seen)
	rec := call(h, "203.0.113.9:4000", map[string]string{HeaderClientIP: "1.2.3.4"})
	if got := rec.Header().Get("X-Seen-Client"); rec.Code != http.StatusOK || got != "203.0.113.9" {
		t.Errorf("remote caller: %d, client %q", rec.Code, got)
	}
	// The frontend on this machine speaks for everyone: unknown client.
	if got := call(h, "127.0.0.1:4000", nil).Header().Get("X-Seen-Client"); got != "" {
		t.Errorf("loopback caller: client %q, want unknown", got)
	}
}

func TestRateLimiter(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	l := NewRateLimiter(60, 3, func() time.Time { return now })
	for i := range 3 {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("request %d refused within the burst", i+1)
		}
	}
	ok, wait := l.Allow("a")
	if ok || wait <= 0 || wait > time.Second {
		t.Errorf("over the burst: allowed %v, wait %v", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Error("another client must not be affected")
	}
	now = now.Add(time.Second) // 60 a minute: one more a second
	if ok, _ := l.Allow("a"); !ok {
		t.Error("not refilled after a second")
	}
	if NewRateLimiter(0, 5, time.Now) != nil {
		t.Error("0 a minute must mean no limit")
	}
	var none *RateLimiter
	if ok, _ := none.Allow("a"); !ok {
		t.Error("a nil limiter must allow everything")
	}
}

func TestRateLimitMiddleware(t *testing.T) {
	l := NewRateLimiter(60, 1, time.Now)
	h := Gate("")(RateLimit(func(*http.Request) *RateLimiter { return l })(seen))
	if rec := call(h, "203.0.113.9:1", nil); rec.Code != http.StatusOK {
		t.Fatalf("first: %d", rec.Code)
	}
	rec := call(h, "203.0.113.9:1", nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("second: %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	// An unknown client (the local frontend without a token) is not counted.
	for range 3 {
		if rec := call(h, "127.0.0.1:1", nil); rec.Code != http.StatusOK {
			t.Errorf("unknown client: %d", rec.Code)
		}
	}
}

func TestSecureHeaders(t *testing.T) {
	rec := call(SecureHeaders(seen), "203.0.113.9:1", nil)
	for k, v := range map[string]string{
		"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
	} {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Error("no Content-Security-Policy")
	}
}
