package crawler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestChromeFetch drives a real Chrome against a local page shaped like a
// group feed: one post embedded in the page, one loaded by a feed request
// after scrolling. It needs Chrome, so it only runs with CRAWLER_BROWSER_TEST=1.
func TestChromeFetch(t *testing.T) {
	if os.Getenv("CRAWLER_BROWSER_TEST") == "" {
		t.Skip("CRAWLER_BROWSER_TEST not set; skipping the test that starts Chrome")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/groups/a", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><body style="height:5000px">
<script type="application/json">{"node":{"post_id":"1","message":{"text":"Bài trong trang"},"creation_time":1796560000}}</script>
<script>addEventListener("scroll", () => { if (!window.done) { window.done = true; fetch("/api/graphql/", {method: "POST"}); } });</script>`)
	})
	mux.HandleFunc("/api/graphql/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"node":{"post_id":"2","message":{"text":"Bài tải khi cuộn"},"creation_time":1796570000}}`)
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<form id="login_form"><input name="pass"></form>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	chrome := Chrome{Scrolls: 1, Path: os.Getenv("CHROME_PATH")}

	page, err := chrome.Fetch(ctx, t.TempDir(), srv.URL+"/groups/a")
	if err != nil {
		t.Fatal(err)
	}
	items := Extract(page.Payloads)
	if page.State != PageOK || len(items) != 2 || items[0].Text != "Bài tải khi cuộn" || items[1].Text != "Bài trong trang" {
		t.Errorf("state = %v, posts = %+v", page.State, items)
	}

	page, err = chrome.Fetch(ctx, t.TempDir(), srv.URL+"/login")
	if err != nil {
		t.Fatal(err)
	}
	if page.State != PageLoggedOut {
		t.Errorf("state on a login page = %v, want PageLoggedOut", page.State)
	}
}

// A crawl that runs out of time is cancelled, which kills Chrome before it can
// clean up. The lock it leaves must not stop the next crawl of that account:
// Chrome would wait for a browser that is no longer running.
func TestAStaleProfileLockIsCleared(t *testing.T) {
	dir := t.TempDir()
	for _, name := range singletonLocks {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	clearSingletonLocks(dir)

	for _, name := range singletonLocks {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still there, so the next crawl would wait for a dead browser", name)
		}
	}
}

// The profile itself must survive: it holds the logged-in session.
func TestClearingLocksKeepsTheSession(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "Default")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	cookies := filepath.Join(session, "Cookies")
	if err := os.WriteFile(cookies, []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}

	clearSingletonLocks(dir)

	if _, err := os.Stat(cookies); err != nil {
		t.Errorf("the session was removed: %v", err)
	}
}
