package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/review"
	"dramadar-backend/internal/seed"
)

const (
	editorEmail    = "bientap@example.com"
	editorPassword = "mat-khau-du-dai-123"
)

// newAdminServer serves the API over a database seeded with the mock posts,
// the drafts, the operations data and one editor account.
func newAdminServer(t *testing.T) *httptest.Server {
	t.Helper()
	pool := dbtest.New(t)
	data, err := seed.LoadFile("../../testdata/mock/data.json")
	if err != nil {
		t.Fatal(err)
	}
	if data.Drafts, err = seed.LoadDraftsFile("../../testdata/mock/drafts.json"); err != nil {
		t.Fatal(err)
	}
	if data.Operations, err = seed.LoadOperationsFile("../../testdata/mock/operations.json"); err != nil {
		t.Fatal(err)
	}
	if err := seed.Run(t.Context(), pool, data, seed.Options{}); err != nil {
		t.Fatal(err)
	}

	deps := NewDeps(pool, discard, func() time.Time { return data.LastUpdated })
	if _, err := deps.Auth.CreateEditor(t.Context(), editorEmail, "Biên tập viên", editorPassword); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewHandler(deps))
	t.Cleanup(srv.Close)
	return srv
}

// call sends a JSON request and decodes a JSON response into out (if non-nil).
func call(t *testing.T, method, url, token string, body, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v\n%s", method, url, err, data)
		}
	}
	return res.StatusCode
}

func login(t *testing.T, base string) string {
	t.Helper()
	var s auth.Session
	if status := call(t, http.MethodPost, base+"/admin/login", "", map[string]string{"email": " BienTap@Example.com ", "password": editorPassword}, &s); status != http.StatusOK {
		t.Fatalf("login: status %d", status)
	}
	if s.Token == "" || s.Editor.Email != editorEmail {
		t.Fatalf("login: unexpected session %+v", s)
	}
	return s.Token
}

func TestAdminAuth(t *testing.T) {
	base := newAdminServer(t).URL + Prefix

	var errBody struct{ Error string }
	if status := call(t, http.MethodPost, base+"/admin/login", "", map[string]string{"email": editorEmail, "password": "sai-mat-khau-roi"}, &errBody); status != http.StatusUnauthorized || errBody.Error == "" {
		t.Errorf("wrong password: status %d, error %q", status, errBody.Error)
	}
	if status := call(t, http.MethodPost, base+"/admin/login", "", map[string]string{"email": "khong-co@example.com", "password": editorPassword}, nil); status != http.StatusUnauthorized {
		t.Errorf("unknown email: status %d, want 401", status)
	}
	if status := call(t, http.MethodGet, base+"/admin/posts", "", nil, nil); status != http.StatusUnauthorized {
		t.Errorf("no token: status %d, want 401", status)
	}
	if status := call(t, http.MethodGet, base+"/admin/posts", "not-a-token", nil, nil); status != http.StatusUnauthorized {
		t.Errorf("bad token: status %d, want 401", status)
	}

	token := login(t, base)
	var me auth.Editor
	if status := call(t, http.MethodGet, base+"/admin/me", token, nil, &me); status != http.StatusOK || me.Email != editorEmail {
		t.Errorf("me: status %d, %+v", status, me)
	}
	if status := call(t, http.MethodPost, base+"/admin/logout", token, nil, nil); status != http.StatusNoContent {
		t.Errorf("logout: status %d", status)
	}
	if status := call(t, http.MethodGet, base+"/admin/me", token, nil, nil); status != http.StatusUnauthorized {
		t.Errorf("token after logout: status %d, want 401", status)
	}
}

func TestAdminReviewWorkflow(t *testing.T) {
	base := newAdminServer(t).URL + Prefix
	token := login(t, base)

	// Drafts are listed most recently crawled first (newest post first within a crawl), with counts per state.
	var list review.ListResponse
	if status := call(t, http.MethodGet, base+"/admin/posts?state=draft", token, nil, &list); status != http.StatusOK {
		t.Fatalf("list: status %d", status)
	}
	ids := make([]string, len(list.Items))
	for i, it := range list.Items {
		ids[i] = it.ID
	}
	if want := []string{"d1", "d2", "d3", "d4"}; !slices.Equal(ids, want) {
		t.Errorf("draft order = %v, want %v", ids, want)
	}
	if want := map[string]int{"draft": 4, "published": 38, "rejected": 1, "removed": 0}; !mapsEqual(list.Counts, want) {
		t.Errorf("counts = %v, want %v", list.Counts, want)
	}

	// Drafts are invisible to the public API.
	if status := call(t, http.MethodGet, base+"/posts/d1", "", nil, nil); status != http.StatusNotFound {
		t.Errorf("public draft: status %d, want 404", status)
	}
	var publicIDs []string
	call(t, http.MethodGet, base+"/posts/ids", "", nil, &publicIDs)
	if slices.Contains(publicIDs, "d1") {
		t.Error("draft listed in public ids")
	}

	// The editor sees the raw text and every media item.
	var d1 review.Post
	call(t, http.MethodGet, base+"/admin/posts/d1", token, nil, &d1)
	if d1.Content == "" || len(d1.Media) != 2 || !slices.Equal(d1.AllowedStates, []string{"published", "rejected"}) {
		t.Fatalf("admin detail: content=%q media=%d allowed=%v", d1.Content, len(d1.Media), d1.AllowedStates)
	}

	// Invalid edits are refused with a message.
	bad := review.Update{Subject: d1.Subject, Summary: " ", Categories: d1.Categories, Status: d1.Status}
	var errBody struct{ Error string }
	if status := call(t, http.MethodPut, base+"/admin/posts/d1", token, bad, &errBody); status != http.StatusUnprocessableEntity || errBody.Error == "" {
		t.Errorf("invalid update: status %d, error %q", status, errBody.Error)
	}

	// Edit, add a news link, publish.
	upd := review.Update{
		Subject: d1.Subject, Location: d1.Location, Summary: "Tóm tắt đã biên tập về spa",
		Tags: []string{"#Mỹ phẩm", "Mỹ phẩm", " Spa "}, Categories: d1.Categories, Status: "verified",
	}
	var updated review.Post
	if status := call(t, http.MethodPut, base+"/admin/posts/d1", token, upd, &updated); status != http.StatusOK {
		t.Fatalf("update: status %d", status)
	}
	if !slices.Equal(updated.Tags, []string{"Mỹ phẩm", "Spa"}) {
		t.Errorf("tags not normalized: %v", updated.Tags)
	}
	links := []review.LinkInput{{Title: "Spa bị phạt", Publisher: "Báo mẫu", URL: "https://example.com/bai-bao", PublishedAt: time.Now()}}
	if status := call(t, http.MethodPut, base+"/admin/posts/d1/links", token, links, nil); status != http.StatusOK {
		t.Fatalf("links: status %d", status)
	}
	var published review.Post
	if status := call(t, http.MethodPost, base+"/admin/posts/d1/state", token, map[string]string{"state": "published"}, &published); status != http.StatusOK {
		t.Fatalf("publish: status %d", status)
	}
	if published.State != "published" || published.PublishedAt == nil || published.ReviewedBy == nil {
		t.Errorf("after publish: state=%s publishedAt=%v reviewedBy=%v", published.State, published.PublishedAt, published.ReviewedBy)
	}
	if len(published.History) != 3 || published.History[0].Action != "state" || published.History[2].Action != "update" {
		t.Errorf("history = %+v", published.History)
	}

	// Now public, with the edits, the text and every media item exactly as crawled, and searchable by the new text.
	var pub post.Detail
	if status := call(t, http.MethodGet, base+"/posts/d1", "", nil, &pub); status != http.StatusOK {
		t.Fatalf("public after publish: status %d", status)
	}
	if pub.Summary != upd.Summary || pub.Content != d1.Content || len(pub.Media) != 2 || len(pub.VerifiedLinks) != 1 || pub.Status != "verified" {
		t.Errorf("public post: summary=%q media=%d links=%d status=%s", pub.Summary, len(pub.Media), len(pub.VerifiedLinks), pub.Status)
	}
	var search post.ListResponse
	call(t, http.MethodGet, base+"/posts?range=all&q=bien+tap+spa", "", nil, &search)
	if search.Matched != 1 || search.Items[0].ID != "d1" {
		t.Errorf("search by edited summary: %+v", search)
	}

	// The workflow forbids skipping states.
	if status := call(t, http.MethodPost, base+"/admin/posts/d5/state", token, map[string]string{"state": "published"}, &errBody); status != http.StatusConflict {
		t.Errorf("rejected → published: status %d, want 409", status)
	}
	if status := call(t, http.MethodPost, base+"/admin/posts/d1/state", token, map[string]string{"state": "bogus"}, nil); status != http.StatusBadRequest {
		t.Errorf("unknown state: status %d, want 400", status)
	}
	if status := call(t, http.MethodGet, base+"/admin/posts/khong-co", token, nil, nil); status != http.StatusNotFound {
		t.Errorf("unknown post: status %d, want 404", status)
	}

	// Taking a post down needs a reason; "other" needs a note. The reason is kept and listed.
	for _, body := range []map[string]string{
		{"state": "removed"},
		{"state": "removed", "reason": "boring"},
		{"state": "removed", "reason": "other"},
	} {
		if status := call(t, http.MethodPost, base+"/admin/posts/d1/state", token, body, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("take down with %v: status %d, want 422", body, status)
		}
	}
	var removed review.Post
	if status := call(t, http.MethodPost, base+"/admin/posts/d1/state", token,
		map[string]string{"state": "removed", "reason": "request", "note": " Chủ spa gửi email "}, &removed); status != http.StatusOK {
		t.Fatalf("take down: status %d", status)
	}
	if removed.Removal == nil || *removed.Removal != (review.Removal{Reason: "request", Note: "Chủ spa gửi email"}) {
		t.Errorf("removal = %+v", removed.Removal)
	}
	var removedList review.ListResponse
	call(t, http.MethodGet, base+"/admin/posts?state=removed", token, nil, &removedList)
	if len(removedList.Items) != 1 || removedList.Items[0].Removal == nil || removedList.Items[0].Removal.Reason != "request" {
		t.Errorf("removed list = %+v", removedList.Items)
	}
	// Published again: the reason is gone
	var again review.Post
	call(t, http.MethodPost, base+"/admin/posts/d1/state", token, map[string]string{"state": "published"}, &again)
	if again.State != "published" || again.Removal != nil {
		t.Errorf("published again: state %s, removal %+v", again.State, again.Removal)
	}
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
