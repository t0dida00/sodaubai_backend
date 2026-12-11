package post

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeStore returns its posts for any filter, oldest first, and records the
// last filter; the Service applies the real matching rules.
type fakeStore struct {
	posts      []Post
	lastFilter Filter
}

func (f *fakeStore) ListPublished(_ context.Context, filter Filter) ([]Post, error) {
	f.lastFilter = filter
	var out []Post
	for _, p := range f.posts {
		if (filter.From == nil || !p.PostedAt.Before(*filter.From)) &&
			(filter.Before == nil || p.PostedAt.Before(*filter.Before)) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *fakeStore) CountPublished(context.Context, *time.Time, *time.Time) (int, error) {
	return len(f.posts), nil
}

func (f *fakeStore) GetPublished(context.Context, string) (Detail, error) {
	return Detail{}, ErrNotFound
}
func (f *fakeStore) ListPublishedIDs(context.Context) ([]string, error) { return nil, nil }
func (f *fakeStore) ListRelated(context.Context, string, []string, int) ([]Post, error) {
	return nil, nil
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func ids(posts []Post) []string {
	out := make([]string, len(posts))
	for i, p := range posts {
		out[i] = p.ID
	}
	return out
}

func TestListRanksExactPhraseFirst(t *testing.T) {
	store := &fakeStore{posts: []Post{
		{ID: "phrase-old", PostedAt: at("2026-12-01T10:00:00+07:00"), PublishedAt: at("2026-12-01T10:00:00+07:00"), Summary: "Kẹt xe ở Cầu Giấy"},
		{ID: "scattered-new", PostedAt: at("2026-12-03T10:00:00+07:00"), PublishedAt: at("2026-12-03T10:00:00+07:00"), Summary: "Giấy phép ở Cầu Rồng"},
		{ID: "phrase-new", PostedAt: at("2026-12-02T10:00:00+07:00"), PublishedAt: at("2026-12-02T10:00:00+07:00"), Summary: "Quận Cầu Giấy mất điện"},
	}}
	svc := NewService(store, func() time.Time { return at("2026-12-06T22:00:00+07:00") })

	res, err := svc.List(t.Context(), Query{Q: "cau giay", Category: CategoryAll, Range: RangeAll, Sort: SortNewest, Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(res.Items), []string{"phrase-new", "phrase-old", "scattered-new"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestTodayIsTheVietnameseCalendarDay(t *testing.T) {
	store := &fakeStore{posts: []Post{
		{ID: "yesterday-vn", PostedAt: at("2026-12-05T23:59:00+07:00")},
		{ID: "early-today-vn", PostedAt: at("2026-12-06T00:30:00+07:00")}, // still Dec 5 in UTC
		{ID: "tomorrow-vn", PostedAt: at("2026-12-07T00:00:00+07:00")},
	}}
	// 01:00 in Vietnam on Dec 6 = 18:00 UTC on Dec 5.
	svc := NewService(store, func() time.Time { return at("2026-12-05T18:00:00Z") })

	res, err := svc.List(t.Context(), Query{Category: CategoryAll, Range: RangeToday, Sort: SortNewest, Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(res.Items); !slices.Equal(got, []string{"early-today-vn"}) {
		t.Errorf("today = %v, want [early-today-vn]", got)
	}
}

func TestListEscapesLikeWildcardsInPatterns(t *testing.T) {
	store := &fakeStore{}
	svc := NewService(store, time.Now)
	if _, err := svc.List(t.Context(), Query{Q: `50% a_b \x`, Category: CategoryAll, Range: RangeAll, Sort: SortNewest, Page: 1}); err != nil {
		t.Fatal(err)
	}
	want := []string{`%50\%%`, `%a\_b%`, `%\\x%`}
	if !slices.Equal(store.lastFilter.Patterns, want) {
		t.Errorf("patterns = %q, want %q", store.lastFilter.Patterns, want)
	}
}

func TestParseQueryTakesATopicEditorsAdded(t *testing.T) {
	for raw, want := range map[string]string{
		"hang-gia":  "hang-gia",  // a topic an editor added
		"lua-dao":   "lua-dao",   // a built-in one
		"all":       "all",       //
		"Hàng giả":  CategoryAll, // a name, not a value
		"hang gia":  CategoryAll, //
		"HANG-GIA":  CategoryAll, //
		"hang_gia":  CategoryAll, //
		"../secret": CategoryAll, //
	} {
		if got := ParseQuery(url.Values{"category": {raw}}).Category; got != want {
			t.Errorf("category %q = %q, want %q", raw, got, want)
		}
	}
}

func TestParseQueryFallsBackToDefaults(t *testing.T) {
	// A category shaped like a word is not a topic value, so it falls back; one that is shaped
	// like a value is taken even when no topic holds it, since editors add topics of their own.
	got := ParseQuery(url.Values{
		"q": {"  quán  "}, "category": {"Không Có"}, "range": {"1y"}, "sort": {"random"}, "page": {"-2"},
	})
	want := Query{Q: "quán", Category: CategoryAll, Range: Range7d, Sort: SortNewest, Page: 1}
	if got != want {
		t.Errorf("ParseQuery = %+v, want %+v", got, want)
	}

	got = ParseQuery(url.Values{"category": {"lua-dao"}, "range": {"7d"}, "sort": {"oldest"}, "page": {"3"}})
	want = Query{Category: "lua-dao", Range: Range7d, Sort: SortOldest, Page: 3}
	if got != want {
		t.Errorf("ParseQuery = %+v, want %+v", got, want)
	}
}

func TestParseQueryCapsKeywords(t *testing.T) {
	long := strings.Repeat("phở ", 100)
	q := ParseQuery(url.Values{"q": {long}})
	if n := len([]rune(q.Q)); n == 0 || n > MaxQueryRunes {
		t.Errorf("query of %d characters kept, want at most %d", n, MaxQueryRunes)
	}
}
