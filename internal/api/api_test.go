package api

import (
	"cmp"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/group"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/seed"
)

// These tests go through a real HTTP server and database to check the wiring
// end to end. The contract tests prove the API answers exactly like the
// frontend's mock API did, using the golden files captured by
// tools/export-mock from the same data.

var discard = slog.New(slog.DiscardHandler)

func TestHealthIsMountedUnderPrefix(t *testing.T) {
	srv := httptest.NewServer(NewHandler(Deps{Logger: discard}))
	t.Cleanup(srv.Close)

	if status, _ := get(t, srv.URL+Prefix+"/health"); status != http.StatusOK {
		t.Errorf("GET %s/health = %d, want 200", Prefix, status)
	}
	if status, _ := get(t, srv.URL+"/health"); status != http.StatusNotFound {
		t.Errorf("GET /health = %d, want 404", status)
	}
}

// newSeededServer serves the API over a database seeded with the mock data,
// with the clock pinned to the mock's "now".
func newSeededServer(t *testing.T) (*httptest.Server, seed.Data) {
	t.Helper()
	pool := dbtest.New(t)
	data, err := seed.LoadFile("../../testdata/mock/data.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Run(t.Context(), pool, data, seed.Options{}); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return data.LastUpdated }
	srv := httptest.NewServer(NewHandler(Deps{
		Logger: discard,
		Posts:  post.NewService(post.NewPGStore(pool), now),
		Groups: group.NewService(pool, now),
	}))
	t.Cleanup(srv.Close)
	return srv, data
}

func TestContract(t *testing.T) {
	srv, data := newSeededServer(t)
	base := srv.URL + Prefix

	t.Run("list posts", func(t *testing.T) {
		var cases []struct {
			Query    post.Query      `json:"query"`
			Response json.RawMessage `json:"response"`
		}
		readGolden(t, "list-posts.json", &cases)
		for _, c := range cases {
			v := url.Values{}
			v.Set("q", c.Query.Q)
			v.Set("category", c.Query.Category)
			v.Set("range", c.Query.Range)
			v.Set("sort", c.Query.Sort)
			v.Set("page", strconv.Itoa(c.Query.Page))
			status, body := get(t, base+"/posts?"+v.Encode())
			if status != http.StatusOK {
				t.Errorf("%v: status %d", c.Query, status)
				continue
			}
			assertSameJSON(t, "GET /posts?"+v.Encode(), body, c.Response, nil)
		}
	})

	t.Run("post detail", func(t *testing.T) {
		var cases map[string]struct {
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		}
		readGolden(t, "posts.json", &cases)
		for id, c := range cases {
			status, body := get(t, base+"/posts/"+url.PathEscape(id))
			if status != c.Status {
				t.Errorf("GET /posts/%s: status %d, want %d", id, status, c.Status)
				continue
			}
			// The mock's detail had no source.logo; the API adds it like in lists.
			assertSameJSON(t, "GET /posts/"+id, body, c.Body, func(v map[string]any) {
				if src, ok := v["source"].(map[string]any); ok {
					delete(src, "logo")
				}
			})
		}
	})

	t.Run("meta", func(t *testing.T) {
		var want json.RawMessage
		readGolden(t, "meta.json", &want)
		_, body := get(t, base+"/meta")
		assertSameJSON(t, "GET /meta", body, want, nil)
	})

	t.Run("post ids", func(t *testing.T) {
		_, body := get(t, base+"/posts/ids")
		var ids []string
		if err := json.Unmarshal(body, &ids); err != nil {
			t.Fatal(err)
		}
		want := make([]string, len(data.Posts))
		for i, p := range data.Posts {
			want[i] = p.ID
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Errorf("ids = %v, want %v", ids, want)
		}
	})

	t.Run("related posts", func(t *testing.T) {
		for _, p := range data.Posts {
			_, body := get(t, base+"/posts/"+p.ID+"/related")
			var got []post.Post
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			gotIDs := make([]string, len(got))
			for i, r := range got {
				gotIDs[i] = r.ID
			}
			if want := expectedRelated(data.Posts, p); !slices.Equal(gotIDs, want) {
				t.Errorf("related(%s) = %v, want %v", p.ID, gotIDs, want)
			}
		}
		if status, _ := get(t, base+"/posts/khong-ton-tai/related"); status != http.StatusNotFound {
			t.Errorf("related of unknown post: status %d, want 404", status)
		}
	})
}

// expectedRelated is the frontend mock's getRelatedPosts (src/server/posts.ts):
// posts sharing the most tags first (newest first on ties), then the newest
// remaining posts, at most post.RelatedLimit.
func expectedRelated(all []post.Detail, p post.Detail) []string {
	shared := func(o post.Detail) int {
		n := 0
		for _, t := range o.Tags {
			if slices.Contains(p.Tags, t) {
				n++
			}
		}
		return n
	}
	var others []post.Detail
	for _, o := range all {
		if o.ID != p.ID {
			others = append(others, o)
		}
	}
	slices.SortStableFunc(others, func(a, b post.Detail) int {
		return cmp.Or(shared(b)-shared(a), b.PostedAt.Compare(a.PostedAt))
	})
	ids := make([]string, 0, post.RelatedLimit)
	for _, o := range others[:min(post.RelatedLimit, len(others))] {
		ids = append(ids, o.ID)
	}
	return ids
}

func get(t *testing.T, url string) (int, []byte) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, body
}

func readGolden(t *testing.T, name string, v any) {
	t.Helper()
	data, err := os.ReadFile("../../testdata/golden/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// timeKeys are compared as instants: the mock mixed "+07:00" and "Z" forms.
var timeKeys = map[string]bool{
	"postedAt": true, "firstCrawledAt": true, "lastUpdatedAt": true, "publishedAt": true, "lastUpdated": true,
}

// assertSameJSON compares two JSON documents after normalizing times;
// adjustGot, if set, is applied to the top-level object of got first.
func assertSameJSON(t *testing.T, label string, got, want []byte, adjustGot func(map[string]any)) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: response is not JSON: %v\n%s", label, err, got)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("%s: golden is not JSON: %v", label, err)
	}
	if m, ok := g.(map[string]any); ok && adjustGot != nil {
		adjustGot(m)
	}
	g, w = normalizeTimes(t, g), normalizeTimes(t, w)
	if !reflect.DeepEqual(g, w) {
		gj, _ := json.MarshalIndent(g, "", "  ")
		wj, _ := json.MarshalIndent(w, "", "  ")
		t.Errorf("%s: response differs from golden\n--- got\n%s\n--- want\n%s", label, gj, wj)
	}
}

func normalizeTimes(t *testing.T, v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			if s, ok := child.(string); ok && timeKeys[k] {
				ts, err := time.Parse(time.RFC3339, s)
				if err != nil {
					t.Fatalf("%s: %q is not RFC 3339: %v", k, s, err)
				}
				v[k] = ts.UTC().Format(time.RFC3339Nano)
				continue
			}
			v[k] = normalizeTimes(t, child)
		}
	case []any:
		for i, child := range v {
			v[i] = normalizeTimes(t, child)
		}
	}
	return v
}
