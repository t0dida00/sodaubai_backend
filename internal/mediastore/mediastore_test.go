package mediastore

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
)

// source is a stand-in for the platform's media server.
func source(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	file := func(path, ctype, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Errorf("%s was asked with credentials", path)
			}
			w.Header().Set("Content-Type", ctype)
			_, _ = io.WriteString(w, body)
		})
	}
	file("/photo.jpg", "image/jpeg", "JPEG-BYTES")
	file("/clip.mp4", "video/mp4", "MP4-BYTES")
	file("/poster.jpg", "image/jpeg", "POSTER-BYTES")
	file("/page.html", "text/html", "<html>")
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://not-allowed.example/photo.jpg", http.StatusFound)
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func setup(t *testing.T) (*pgxpool.Pool, *Service, Dir, *httptest.Server) {
	t.Helper()
	pool := dbtest.New(t)
	srv := source(t)
	dir, err := NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(pool, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	redirects := svc.HTTP.CheckRedirect
	svc.HTTP = srv.Client()
	svc.HTTP.CheckRedirect = redirects
	svc.Hosts = []string{"127.0.0.1"}

	exec(t, pool, `INSERT INTO tracked_groups (id, name, url) VALUES ('g', 'Nhóm', 'https://example.com/g')`)
	return pool, svc, dir, srv
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func post(t *testing.T, pool *pgxpool.Pool, id, state string) {
	t.Helper()
	exec(t, pool, `INSERT INTO posts (id, group_id, external_id, url, state, posted_at, summary, content, content_hash,
	                                  verify_status, ai_summary, search_folded)
	               VALUES ($1, 'g', $1, 'https://example.com/p', $2::post_state, now(), 't', 'c', 'h', 'unverified', '', 't')`, id, state)
}

func media(t *testing.T, pool *pgxpool.Pool, postID, id, kind, src string, poster *string) {
	t.Helper()
	exec(t, pool, `INSERT INTO media (post_id, id, position, type, src, poster, width, height)
	               VALUES ($1, $2, 0, $3, $4, $5, 100, 100)`, postID, id, kind, src, poster)
}

func keys(t *testing.T, pool *pgxpool.Pool, postID, id string) (key, poster *string, attempts int, failure *string) {
	t.Helper()
	err := pool.QueryRow(context.Background(),
		`SELECT stored_key, stored_poster_key, store_attempts, store_error FROM media WHERE post_id = $1 AND id = $2`, postID, id).
		Scan(&key, &poster, &attempts, &failure)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func get(t *testing.T, svc *Service, key string) *httptest.ResponseRecorder {
	t.Helper()
	r := httpx.NewRouter("/api/v1")
	Register(r, svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/media/"+key, nil))
	return rec
}

func TestStoresCrawledMediaAndServesIt(t *testing.T) {
	pool, svc, dir, srv := setup(t)
	ctx := context.Background()
	post(t, pool, "p1", "published")
	poster := srv.URL + "/poster.jpg"
	media(t, pool, "p1", "img1", "image", srv.URL+"/photo.jpg", nil)
	media(t, pool, "p1", "vid1", "video", srv.URL+"/clip.mp4", &poster)
	// Sample media of the mock data is not an address to download
	media(t, pool, "p1", "mock", "image", "/mock/image-1.svg", nil)
	// Only published posts get a copy: a draft's media waits until it is published
	post(t, pool, "waiting", "draft")
	media(t, pool, "waiting", "img1", "image", srv.URL+"/photo.jpg", nil)

	res, err := svc.RunOnce(ctx)
	if err != nil || res != (Result{Stored: 2}) {
		t.Fatalf("RunOnce = %+v, %v; want 2 stored", res, err)
	}
	img, _, _, _ := keys(t, pool, "p1", "img1")
	vid, vidPoster, _, _ := keys(t, pool, "p1", "vid1")
	if img == nil || !ValidKey(*img) || !strings.HasSuffix(*img, ".jpg") {
		t.Fatalf("image key = %v", img)
	}
	if vid == nil || !strings.HasSuffix(*vid, ".mp4") || vidPoster == nil || !strings.HasSuffix(*vidPoster, ".jpg") {
		t.Fatalf("video keys = %v, %v", vid, vidPoster)
	}
	if mock, _, attempts, _ := keys(t, pool, "p1", "mock"); mock != nil || attempts != 0 {
		t.Errorf("mock media was touched: key %v, attempts %d", mock, attempts)
	}
	if stored, _ := dir.Keys(ctx); len(stored) != 3 {
		t.Errorf("files = %v, want 3", stored)
	}

	if waiting, _, attempts, _ := keys(t, pool, "waiting", "img1"); waiting != nil || attempts != 0 {
		t.Errorf("a draft's media was copied: key %v, attempts %d", waiting, attempts)
	}
	// Nothing is downloaded twice
	if res, err := svc.RunOnce(ctx); err != nil || res != (Result{}) {
		t.Errorf("second RunOnce = %+v, %v; want nothing", res, err)
	}
	// Once published, the draft gets its copy on the next pass
	exec(t, pool, `UPDATE posts SET state = 'published' WHERE id = 'waiting'`)
	if res, err := svc.RunOnce(ctx); err != nil || res != (Result{Stored: 1}) {
		t.Errorf("after publishing = %+v, %v; want 1 stored", res, err)
	}

	rec := get(t, svc, *img)
	if rec.Code != http.StatusOK || rec.Body.String() != "JPEG-BYTES" || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("GET image = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if rec := get(t, svc, *vid); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "video/mp4" {
		t.Errorf("GET video = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := get(t, svc, *vidPoster); rec.Code != http.StatusOK || rec.Body.String() != "POSTER-BYTES" {
		t.Errorf("GET poster = %d %q", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{"0123456789abcdef0123456789abcdef.jpg", "..%2F..%2Fetc%2Fpasswd", "x.jpg"} {
		if rec := get(t, svc, bad); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", bad, rec.Code)
		}
	}

	// A post that is taken down takes its stored media offline
	exec(t, pool, `UPDATE posts SET state = 'removed' WHERE id = 'p1'`)
	if rec := get(t, svc, *img); rec.Code != http.StatusNotFound {
		t.Errorf("GET image of a removed post = %d, want 404", rec.Code)
	}
}

func TestFailedDownloadsAreRecordedAndGivenUp(t *testing.T) {
	pool, svc, dir, srv := setup(t)
	ctx := context.Background()
	post(t, pool, "p1", "published")
	media(t, pool, "p1", "gone", "image", srv.URL+"/missing.jpg", nil)
	media(t, pool, "p1", "page", "image", srv.URL+"/page.html", nil)
	media(t, pool, "p1", "wrongkind", "image", srv.URL+"/clip.mp4", nil)
	media(t, pool, "p1", "host", "image", "https://not-allowed.example/photo.jpg", nil)
	media(t, pool, "p1", "redirect", "image", srv.URL+"/elsewhere", nil)

	for pass := 1; pass <= MaxAttempts; pass++ {
		res, err := svc.RunOnce(ctx)
		if err != nil || res != (Result{Failed: 5}) {
			t.Fatalf("pass %d = %+v, %v; want 5 failed", pass, res, err)
		}
	}
	// Given up after MaxAttempts
	if res, err := svc.RunOnce(ctx); err != nil || res != (Result{}) {
		t.Errorf("after giving up = %+v, %v; want nothing tried", res, err)
	}
	for id, want := range map[string]string{
		"gone": "answered 404", "page": "not image", "wrongkind": "not image", "host": "not a known media server", "redirect": "not a known media server",
	} {
		key, _, attempts, failure := keys(t, pool, "p1", id)
		if key != nil || attempts != MaxAttempts || failure == nil || !strings.Contains(*failure, want) {
			t.Errorf("%s: key %v, attempts %d, error %v; want error containing %q", id, key, attempts, failure, want)
		}
	}
	if stored, _ := dir.Keys(ctx); len(stored) != 0 {
		t.Errorf("files = %v, want none", stored)
	}
}

func TestSweepDeletesFilesOfDeletedPosts(t *testing.T) {
	pool, svc, dir, srv := setup(t)
	ctx := context.Background()
	post(t, pool, "kept", "published")
	post(t, pool, "deleted", "published")
	media(t, pool, "kept", "img1", "image", srv.URL+"/photo.jpg", nil)
	media(t, pool, "deleted", "img1", "image", srv.URL+"/photo.jpg", nil)
	if _, err := svc.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	kept, _, _, _ := keys(t, pool, "kept", "img1")

	exec(t, pool, `DELETE FROM posts WHERE id = 'deleted'`)
	n, err := svc.Sweep(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v; want 1", n, err)
	}
	if stored, _ := dir.Keys(ctx); len(stored) != 1 || stored[0] != *kept {
		t.Errorf("files = %v, want only %s", stored, *kept)
	}
}

func TestIsSourceURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://scontent.xx.fbcdn.net/v/t39/1.jpg": true,
		"https://fbcdn.net/a.jpg":                   true,
		"http://scontent.xx.fbcdn.net/a.jpg":        false,
		"https://fbcdn.net.evil.example/a.jpg":      false,
		"https://evil.example/a.jpg":                false,
		"javascript:alert(1)":                       false,
	} {
		if got := IsSourceURL(raw); got != want {
			t.Errorf("IsSourceURL(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestStoresChannelLogosAndServesThem(t *testing.T) {
	pool, svc, dir, srv := setup(t)
	ctx := context.Background()
	exec(t, pool, `UPDATE tracked_groups SET logo = $1 WHERE id = 'g'`, srv.URL+"/photo.jpg")
	// A channel whose avatar cannot be fetched is given up after MaxAttempts
	exec(t, pool, `INSERT INTO tracked_groups (id, name, url, logo) VALUES ('h', 'Nhóm H', 'https://example.com/h', $1)`, srv.URL+"/missing.jpg")

	res, err := svc.RunOnce(ctx)
	if err != nil || res != (Result{Stored: 1, Failed: 1}) {
		t.Fatalf("RunOnce = %+v, %v; want 1 stored and 1 failed", res, err)
	}
	var key *string
	var attempts int
	if err := pool.QueryRow(ctx, `SELECT logo_stored_key, logo_attempts FROM tracked_groups WHERE id = 'g'`).Scan(&key, &attempts); err != nil {
		t.Fatal(err)
	}
	if key == nil || !ValidKey(*key) || !strings.HasSuffix(*key, ".jpg") || attempts != 0 {
		t.Fatalf("logo key = %v, attempts %d", key, attempts)
	}
	// The copy is served like a post's media, and the sweep keeps it
	if rec := get(t, svc, *key); rec.Code != http.StatusOK {
		t.Errorf("GET logo = %d", rec.Code)
	}
	if n, err := svc.Sweep(ctx); err != nil || n != 0 {
		t.Errorf("sweep deleted %d files, %v; want none", n, err)
	}
	if files, _ := dir.Keys(ctx); len(files) != 1 {
		t.Errorf("files = %v, want 1", files)
	}

	// Nothing is downloaded twice; a new address (as the crawler records it) starts again
	if res, err := svc.RunOnce(ctx); err != nil || res != (Result{Failed: 1}) {
		t.Errorf("second RunOnce = %+v, %v; want only the failing one", res, err)
	}
	next := srv.URL + "/poster.jpg"
	if err := sqlc.New(pool).SetChannelLogo(ctx, sqlc.SetChannelLogoParams{ID: "g", Logo: &next}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT logo_stored_key FROM tracked_groups WHERE id = 'g'`).Scan(&key); err != nil || key != nil {
		t.Errorf("a new address keeps the old copy: %v, %v", key, err)
	}
	if res, err := svc.RunOnce(ctx); err != nil || res.Stored != 1 {
		t.Errorf("after the new address = %+v, %v; want it stored again", res, err)
	}
}
