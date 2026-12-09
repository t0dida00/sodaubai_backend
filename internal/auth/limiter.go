package auth

import (
	"sync"
	"time"
)

// Failed-login throttling, kept in memory (per API process), in two layers:
//
//   - per client and email: maxFailures within failureWindow. A password
//     guesser is stopped, and someone else's failures from another address do
//     not lock the editor out.
//   - per email, from every client: maxEmailFailures within emailWindow. This
//     bounds guessing spread over many addresses, at a threshold far above
//     what a person mistyping reaches.
//
// An attempt is counted before the password is checked, in the same step as
// the check against the limit, so parallel requests cannot get more tries.
const (
	maxFailures      = 5
	failureWindow    = 15 * time.Minute
	maxEmailFailures = 50
	emailWindow      = time.Hour
)

// limiter counts the attempts of each key within a window.
type limiter struct {
	mu       sync.Mutex
	now      func() time.Time
	max      int
	window   time.Duration
	attempts map[string][]time.Time
	swept    time.Time
}

func newLimiter(now func() time.Time, max int, window time.Duration) *limiter {
	return &limiter{now: now, max: max, window: window, attempts: map[string][]time.Time{}, swept: now()}
}

// recent drops the attempts older than the window; callers hold mu.
func (l *limiter) recent(key string, now time.Time) []time.Time {
	cutoff := now.Add(-l.window)
	kept := l.attempts[key][:0]
	for _, t := range l.attempts[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, key)
		return nil
	}
	l.attempts[key] = kept
	return kept
}

// take counts one attempt for key, unless key already reached the limit:
// then it returns false and counts nothing.
func (l *limiter) take(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	tries := l.recent(key, now)
	if len(tries) >= l.max {
		return false
	}
	l.attempts[key] = append(tries, now)
	return true
}

// reset forgets key's attempts (after a successful login).
func (l *limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}

// sweep drops the keys with no attempt left in the window, once per window,
// so keys tried once are not kept forever; callers hold mu.
func (l *limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < l.window {
		return
	}
	l.swept = now
	for key := range l.attempts {
		l.recent(key, now)
	}
}
