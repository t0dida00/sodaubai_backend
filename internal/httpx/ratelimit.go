package httpx

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// MsgTooManyRequests is shown when a client sent too many requests.
const MsgTooManyRequests = "Bạn thao tác quá nhanh, vui lòng thử lại sau ít phút"

// maxClients bounds the memory of one limiter: past it, the idle clients are
// forgotten, and if that is not enough, every client is.
const maxClients = 100_000

// RateLimiter allows each client perMinute requests a minute on average, and
// up to burst at once (a token bucket per client). It is kept in memory, so
// the limits are per API process.
type RateLimiter struct {
	mu        sync.Mutex
	perSecond float64
	burst     float64
	now       func() time.Time
	clients   map[string]*bucket
	swept     time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

// NewRateLimiter returns a limiter, or nil (no limit) when perMinute is 0 or less.
func NewRateLimiter(perMinute, burst int, now func() time.Time) *RateLimiter {
	if perMinute <= 0 {
		return nil
	}
	return &RateLimiter{
		perSecond: float64(perMinute) / 60, burst: float64(max(burst, 1)),
		now: now, clients: map[string]*bucket{}, swept: now(),
	}
}

// Allow takes one request from client's bucket. When the bucket is empty it
// returns false and how long until the next request is allowed.
func (l *RateLimiter) Allow(client string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)

	b, ok := l.clients[client]
	if !ok {
		b = &bucket{tokens: l.burst, at: now}
		l.clients[client] = b
	}
	b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.perSecond)
	b.at = now
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) / l.perSecond * float64(time.Second))
	}
	b.tokens--
	return true, 0
}

// sweep forgets the clients whose bucket is full again (they have been idle
// long enough), at most once a minute or when there are too many; callers hold mu.
func (l *RateLimiter) sweep(now time.Time) {
	if now.Sub(l.swept) < time.Minute && len(l.clients) < maxClients {
		return
	}
	l.swept = now
	refill := time.Duration(l.burst / l.perSecond * float64(time.Second))
	for k, b := range l.clients {
		if now.Sub(b.at) >= refill {
			delete(l.clients, k)
		}
	}
	if len(l.clients) >= maxClients {
		clear(l.clients)
	}
}

// RateLimit answers 429 (with Retry-After) to a client over the limit that
// pick chooses for its request; pick returns nil for a request without limit.
// The client is ClientIP; an unknown client ("") is not limited.
func RateLimit(pick func(r *http.Request) *RateLimiter) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			client := ClientIP(r)
			if client == "" { // the frontend speaking for every visitor: no per-client count
				next.ServeHTTP(w, r)
				return
			}
			if ok, wait := pick(r).Allow(client); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
				Error(w, http.StatusTooManyRequests, MsgTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
