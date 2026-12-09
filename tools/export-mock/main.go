// Command export-mock captures the frontend's mock data and mock API
// responses over HTTP, so the Go backend can seed the same data and prove it
// answers identically (contract tests in internal/post).
//
// Start the frontend (`npm run build && npm run start` in ../dramarada), then:
//
//	go run ./tools/export-mock -base http://localhost:3000 -out testdata
//
// Output:
//
//	<out>/mock/data.json          groups + every post with full details (input of cmd/seed)
//	<out>/golden/list-posts.json  GET /api/posts for a matrix of queries
//	<out>/golden/posts.json       GET /api/posts/{id} for every id (+ one unknown id → 404)
//	<out>/golden/meta.json        GET /api/meta
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// lastUpdated is LAST_UPDATED in dramarada src/server/mock/posts.ts: the
// mock's fixed "now". It is not exposed by the mock API as such.
const lastUpdated = "2026-12-06T22:00:00+07:00"

type listQuery struct {
	Q        string `json:"q"`
	Category string `json:"category"`
	Range    string `json:"range"`
	Sort     string `json:"sort"`
	Page     int    `json:"page"`
}

type listCase struct {
	Query    listQuery       `json:"query"`
	Response json.RawMessage `json:"response"`
}

type golden struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func main() {
	base := flag.String("base", "http://localhost:3000", "frontend base URL")
	out := flag.String("out", "testdata", "output directory")
	flag.Parse()

	c := &client{base: *base, http: &http.Client{Timeout: 30 * time.Second}}

	// Meta: groups (without the computed postCount) for the seed, full body as golden.
	meta := c.get("/api/meta")
	var metaBody struct {
		Groups []map[string]any `json:"groups"`
	}
	must(json.Unmarshal(meta.Body, &metaBody))
	for _, g := range metaBody.Groups {
		delete(g, "postCount")
	}
	write(*out, "golden/meta.json", meta.Body)

	// Every post id, by paging through all posts.
	var ids []string
	for page := 1; ; page++ {
		res := c.get("/api/posts?range=all&sort=oldest&page=" + strconv.Itoa(page))
		var body struct {
			Items   []struct{ ID string } `json:"items"`
			Page    int                   `json:"page"`
			Matched int                   `json:"matched"`
		}
		must(json.Unmarshal(res.Body, &body))
		if body.Page != page {
			break
		}
		for _, it := range body.Items {
			ids = append(ids, it.ID)
		}
	}

	// Details; posts answering 404 have no details and are not seeded.
	posts := map[string]golden{}
	var seedPosts []json.RawMessage
	for _, id := range append(ids, "khong-ton-tai") {
		res := c.get("/api/posts/" + url.PathEscape(id))
		posts[id] = res
		if res.Status == http.StatusOK {
			seedPosts = append(seedPosts, res.Body)
		}
	}
	write(*out, "golden/posts.json", posts)

	write(*out, "mock/data.json", map[string]any{
		"lastUpdated": lastUpdated,
		"groups":      metaBody.Groups,
		"posts":       seedPosts,
	})

	// List responses for a matrix of queries.
	qs := []string{"", "quan", "quán", "cau giay", "giấy cầu", "lua dao", "shop a", "a", "đa", "khong-co-ket-qua"}
	categories := []string{"all", "lua-dao", "au-da", "hoc-duong"}
	ranges := []string{"today", "7d", "30d", "all"}
	sorts := []string{"newest", "oldest"}
	var lists []listCase
	add := func(q listQuery) {
		v := url.Values{}
		v.Set("q", q.Q)
		v.Set("category", q.Category)
		v.Set("range", q.Range)
		v.Set("sort", q.Sort)
		v.Set("page", strconv.Itoa(q.Page))
		lists = append(lists, listCase{Query: q, Response: c.get("/api/posts?" + v.Encode()).Body})
	}
	for _, q := range qs {
		for _, cat := range categories {
			for _, r := range ranges {
				for _, s := range sorts {
					add(listQuery{Q: q, Category: cat, Range: r, Sort: s, Page: 1})
				}
			}
		}
	}
	for _, page := range []int{2, 3, 4, 99} {
		add(listQuery{Category: "all", Range: "all", Sort: "newest", Page: page})
	}
	write(*out, "golden/list-posts.json", lists)

	fmt.Printf("exported %d posts (%d with details), %d list queries to %s\n", len(ids), len(seedPosts), len(lists), *out)
}

type client struct {
	base string
	http *http.Client
}

func (c *client) get(path string) golden {
	res, err := c.http.Get(c.base + path)
	must(err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	must(err)
	if !json.Valid(body) {
		log.Fatalf("GET %s: response is not JSON (status %d)", path, res.StatusCode)
	}
	return golden{Status: res.StatusCode, Body: body}
}

func write(dir, name string, v any) {
	path := filepath.Join(dir, name)
	must(os.MkdirAll(filepath.Dir(path), 0o755))
	var data []byte
	var err error
	if raw, ok := v.(json.RawMessage); ok {
		var indented any
		must(json.Unmarshal(raw, &indented))
		data, err = json.MarshalIndent(indented, "", "  ")
	} else {
		data, err = json.MarshalIndent(v, "", "  ")
	}
	must(err)
	must(os.WriteFile(path, append(data, '\n'), 0o644))
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
