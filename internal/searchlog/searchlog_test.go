package searchlog

import (
	"context"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
)

func TestNormalizeQuery(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"  Spa   Mẫu K ", "spa mẫu k", true},
		{"Quán", "quán", true},
		{"Quén", "quén", true}, // NFD input is stored as NFC
		{"a", "a", false},
		{"<script>alert(1)</script>", "", false}, // code is never logged
		{"   ", "", false},
	} {
		got, ok := NormalizeQuery(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeQuery(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	long := make([]rune, maxRunes+1)
	for i := range long {
		long[i] = 'x'
	}
	if _, ok := NormalizeQuery(string(long)); ok {
		t.Error("over-long keyword accepted")
	}
}

func TestRepeatsCountOncePerMinute(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	r := newRepeats(func() time.Time { return now })

	if !r.first("203.0.113.9", "spa") {
		t.Fatal("first search not counted")
	}
	now = now.Add(30 * time.Second)
	if r.first("203.0.113.9", "spa") {
		t.Error("same visitor, same keyword within a minute: counted again")
	}
	if !r.first("203.0.113.9", "lừa đảo") || !r.first("198.51.100.7", "spa") {
		t.Error("another keyword, or another visitor, must count")
	}
	now = now.Add(31 * time.Second)
	if !r.first("203.0.113.9", "spa") {
		t.Error("not counted again after a minute")
	}
	// The frontend without a token speaks for everyone: it cannot be told apart.
	if !r.first("", "spa") || !r.first("", "spa") {
		t.Error("an unknown client's searches must all count")
	}
	// Old entries are forgotten.
	now = now.Add(2 * RepeatWindow)
	r.first("192.0.2.1", "x")
	if len(r.seen) != 1 {
		t.Errorf("%d entries kept, want only the new one", len(r.seen))
	}
}

func TestRecordCountsAVisitorsKeywordOncePerMinute(t *testing.T) {
	pool := dbtest.New(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	svc := NewService(pool, func() time.Time { return now })

	for _, search := range []struct{ client, q string }{
		{"203.0.113.9", "Spa Mẫu K"},
		{"203.0.113.9", "  spa   mẫu k "}, // the same keyword once normalized
		{"203.0.113.9", "spa mẫu k"},
		{"198.51.100.7", "spa mẫu k"},
	} {
		if err := svc.Record(ctx, search.client, search.q); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(RepeatWindow)
	if err := svc.Record(ctx, "203.0.113.9", "spa mẫu k"); err != nil {
		t.Fatal(err)
	}
	top, err := svc.Top(ctx, time.Time{}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 1 || top[0] != (Count{Query: "spa mẫu k", Count: 3}) {
		t.Errorf("top = %+v, want spa mẫu k counted 3 times", top)
	}
}
