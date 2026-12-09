package auth

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimiterStopsAfterMaxAttempts(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	l := newLimiter(func() time.Time { return now }, maxFailures, failureWindow)

	for range maxFailures {
		if !l.take("a") {
			t.Fatal("stopped too early")
		}
	}
	if l.take("a") {
		t.Error("not stopped after max attempts")
	}
	if !l.take("b") {
		t.Error("another key must not be affected")
	}
	now = now.Add(failureWindow + time.Second)
	if !l.take("a") {
		t.Error("still stopped after the window")
	}
}

func TestLimiterResets(t *testing.T) {
	now := time.Now()
	l := newLimiter(func() time.Time { return now }, maxFailures, failureWindow)
	for range maxFailures {
		l.take("a")
	}
	l.reset("a")
	if !l.take("a") {
		t.Error("attempts before a successful login must not count")
	}
}

func TestLimiterCannotBeRacedPast(t *testing.T) {
	l := newLimiter(time.Now, maxFailures, failureWindow)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if l.take("a") {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if n := allowed.Load(); n != maxFailures {
		t.Errorf("%d parallel attempts allowed, want %d", n, maxFailures)
	}
}

func TestLimiterForgetsIdleKeys(t *testing.T) {
	now := time.Now()
	l := newLimiter(func() time.Time { return now }, maxFailures, failureWindow)
	for _, k := range []string{"a", "b", "c"} {
		l.take(k)
	}
	now = now.Add(failureWindow + time.Second)
	l.take("d")
	if len(l.attempts) != 1 {
		t.Errorf("%d keys kept, want only the new one", len(l.attempts))
	}
}
