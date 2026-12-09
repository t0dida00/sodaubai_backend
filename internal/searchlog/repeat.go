package searchlog

import (
	"sync"
	"time"
)

// RepeatWindow: a visitor searching the same keyword again within this time
// is not counted again, so one visitor cannot push a keyword up the "most
// searched" list by repeating it.
const RepeatWindow = time.Minute

// maxRemembered bounds the memory of the repeat check; past it, every entry
// is forgotten (a repeat may then be counted once more).
const maxRemembered = 100_000

// repeats remembers, in memory only, which visitor searched which keyword
// within RepeatWindow. The visitor's address is never stored in the database
// or logged: it is only kept here for the window.
type repeats struct {
	mu    sync.Mutex
	now   func() time.Time
	seen  map[string]time.Time
	swept time.Time
}

func newRepeats(now func() time.Time) *repeats {
	return &repeats{now: now, seen: map[string]time.Time{}, swept: now()}
}

// first reports whether client has not searched query within RepeatWindow,
// and remembers this search. An unknown client ("": the frontend speaking for
// every visitor) cannot be told apart, so every search of it counts.
func (r *repeats) first(client, query string) bool {
	if client == "" {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.sweep(now)
	key := client + "\x00" + query
	if at, ok := r.seen[key]; ok && now.Sub(at) < RepeatWindow {
		return false
	}
	r.seen[key] = now
	return true
}

// sweep forgets the searches older than the window, at most once a window
// (or when there are too many); callers hold mu.
func (r *repeats) sweep(now time.Time) {
	if now.Sub(r.swept) < RepeatWindow && len(r.seen) < maxRemembered {
		return
	}
	r.swept = now
	for k, at := range r.seen {
		if now.Sub(at) >= RepeatWindow {
			delete(r.seen, k)
		}
	}
	if len(r.seen) >= maxRemembered {
		clear(r.seen)
	}
}
