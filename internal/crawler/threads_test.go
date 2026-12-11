package crawler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestParseThreadsURLReadsOnePost(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		author string
		code   string
	}{
		{"https://www.threads.com/@someone/post/ABC12345", "someone", "ABC12345"},
		{"https://threads.com/@someone/post/ABC12345", "someone", "ABC12345"},
		// The old host still answers.
		{"https://www.threads.net/@someone/post/ABC12345", "someone", "ABC12345"},
		// A shared link carries tracking parameters; they say who shared it, so they are dropped.
		{"https://www.threads.com/@someone/post/ABC12345?xmt=abc123", "someone", "ABC12345"},
		{"https://www.threads.com/@someone/post/ABC12345/", "someone", "ABC12345"},
		{"https://www.threads.com/@a.name_1/post/A-b_C12", "a.name_1", "A-b_C12"},
	} {
		link, ok := ParseThreadsURL(tc.raw)
		if !ok {
			t.Errorf("%s: refused", tc.raw)
			continue
		}
		if link.Author != tc.author || link.Code != tc.code {
			t.Errorf("%s: author %q code %q", tc.raw, link.Author, link.Code)
		}
		// Whatever the host and the query, the address stored is the canonical one.
		if want := "https://www.threads.com/@" + tc.author + "/post/" + tc.code; link.URL != want {
			t.Errorf("%s: stored as %q, want %q", tc.raw, link.URL, want)
		}
	}
}

// Anything that is not one post is refused: there is nothing to analyse on a
// profile or a feed, and another site must never be opened with our session.
func TestParseThreadsURLRefusesAnythingElse(t *testing.T) {
	for _, raw := range []string{
		"https://www.threads.com/@someone",
		"https://www.threads.com/",
		"https://www.threads.com/search?q=drama",
		"https://www.threads.com/@someone/post/",
		"https://www.facebook.com/groups/123",
		"https://threads.com.evil.example/@a/post/ABC12345",
		"https://user:pass@www.threads.com/@a/post/ABC12345",
		"not a url",
		"",
	} {
		if _, ok := ParseThreadsURL(raw); ok {
			t.Errorf("%q was accepted", raw)
		}
	}
}

// A page carries the post asked for and the replies under it. Only the post
// whose shortcode is in the address is ours; a reply is someone else's post.
func TestExtractThreadsPostTakesOnlyThePostAsked(t *testing.T) {
	page := `{"data":{"items":[
	  {"code":"WANTED1","taken_at":1765000000,"caption":{"text":"Bài cần lấy"},
	   "user":{"username":"author1","full_name":"Author One"}},
	  {"code":"REPLY999","taken_at":1765000600,"caption":{"text":"Một bình luận"},
	   "user":{"username":"someone_else"}}
	]}}`

	it, ok := ExtractThreadsPost([]string{page}, "WANTED1")
	if !ok {
		t.Fatal("the post was not found")
	}
	if it.Text != "Bài cần lấy" {
		t.Errorf("text %q", it.Text)
	}
	if it.Author != "author1" {
		t.Errorf("author %q, want the user name", it.Author)
	}
	if it.ExternalID != "WANTED1" {
		t.Errorf("id %q", it.ExternalID)
	}
	if want := time.Unix(1765000000, 0).UTC(); !it.PostedAt.Equal(want) {
		t.Errorf("posted at %v, want %v", it.PostedAt, want)
	}
}

// A post page that never loaded, or a post that is gone, leaves nothing to analyse.
func TestExtractThreadsPostReportsAMissingPost(t *testing.T) {
	for _, name := range []string{"empty page", "only replies", "no text", "no time"} {
		var payload string
		switch name {
		case "empty page":
			payload = `{"data":{}}`
		case "only replies":
			payload = `{"items":[{"code":"OTHER1","taken_at":1765000000,"caption":{"text":"x"}}]}`
		case "no text":
			payload = `{"items":[{"code":"WANTED1","taken_at":1765000000,"caption":null}]}`
		case "no time":
			payload = `{"items":[{"code":"WANTED1","caption":{"text":"x"}}]}`
		}
		if _, ok := ExtractThreadsPost([]string{payload}, "WANTED1"); ok {
			t.Errorf("%s: a post was reported", name)
		}
	}
}

func TestExtractThreadsPostReadsPhotosAndVideos(t *testing.T) {
	page := `{"items":[{"code":"W1","taken_at":1765000000,"caption":{"text":"có ảnh"},
	  "user":{"username":"a"},
	  "carousel_media":[
	    {"image_versions2":{"candidates":[
	      {"url":"https://scontent.cdninstagram.com/small.jpg","width":320,"height":240},
	      {"url":"https://scontent.cdninstagram.com/big.jpg","width":1080,"height":810}]}},
	    {"image_versions2":{"candidates":[{"url":"https://scontent.cdninstagram.com/poster.jpg","width":640,"height":480}]},
	     "video_versions":[{"url":"https://scontent.cdninstagram.com/v.mp4","width":720,"height":1280}]}
	  ]}]}`

	it, ok := ExtractThreadsPost([]string{page}, "W1")
	if !ok {
		t.Fatal("the post was not found")
	}
	// The largest rendition of the photo, and the video kept apart from it.
	if len(it.Images) != 1 || it.Images[0].URL != "https://scontent.cdninstagram.com/big.jpg" {
		t.Errorf("images %+v", it.Images)
	}
	if len(it.Videos) != 1 || it.Videos[0].URL != "https://scontent.cdninstagram.com/v.mp4" {
		t.Fatalf("videos %+v", it.Videos)
	}
	// A video's own still is its poster, not a photo of the post.
	if it.Videos[0].Poster != "https://scontent.cdninstagram.com/poster.jpg" {
		t.Errorf("poster %q", it.Videos[0].Poster)
	}
}

// The same post arrives several times in a page, sometimes partially.
func TestExtractThreadsPostMergesPartialCopies(t *testing.T) {
	page := `{"a":{"items":[{"code":"W1","taken_at":1765000000,"caption":{"text":""},"user":{}}]},
	          "b":{"items":[{"code":"W1","taken_at":1765000000,"caption":{"text":"đầy đủ"},"user":{"username":"a"}}]}}`
	it, ok := ExtractThreadsPost([]string{page}, "W1")
	if !ok {
		t.Fatal("the post was not found")
	}
	if it.Text != "đầy đủ" || it.Author != "a" {
		t.Errorf("merged to text %q author %q", it.Text, it.Author)
	}
}

// threadsPage is the JSON a Threads post page loads, cut down to what is read.
const threadsPage = `{"data":{"items":[
  {"code":"WANTED1","taken_at":1796560000,"caption":{"text":"Tố một cửa hàng ở Quận 1"},
   "user":{"username":"nguoi_dung"},
   "image_versions2":{"candidates":[{"url":"https://scontent.cdninstagram.com/a.jpg","width":1080,"height":720}]}}
]}}`

func threadsService(t *testing.T, pool *pgxpool.Pool, page Page, err error) (*Service, *fakeFetcher) {
	t.Helper()
	fetch := &fakeFetcher{page: page, err: err}
	return newService(pool, fetch), fetch
}

func TestReadThreadsPostStoresADraft(t *testing.T) {
	pool, ctx := setup(t)
	svc, fetch := threadsService(t, pool, Page{Payloads: []string{threadsPage}}, nil)

	res, err := svc.ReadThreadsPost(ctx, "https://www.threads.com/@nguoi_dung/post/WANTED1?xmt=track")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !res.Created || res.PostID != "th-WANTED1" {
		t.Fatalf("result %+v", res)
	}
	// The address opened is the canonical one, without the sharer's tracking parameters.
	if len(fetch.calls) != 1 || !strings.HasSuffix(fetch.calls[0], "https://www.threads.com/@nguoi_dung/post/WANTED1") {
		t.Errorf("opened %v", fetch.calls)
	}

	// The draft is what the classifier and the analysis agents pick up.
	var state, origin, group, author, content string
	if err := pool.QueryRow(ctx,
		`SELECT state::text, origin, group_id, author, content FROM posts WHERE id = 'th-WANTED1'`,
	).Scan(&state, &origin, &group, &author, &content); err != nil {
		t.Fatal(err)
	}
	if state != "draft" || origin != "manual" || group != ThreadsChannelID {
		t.Errorf("stored as state=%q origin=%q group=%q", state, origin, group)
	}
	if author != "nguoi_dung" || content != "Tố một cửa hàng ở Quận 1" {
		t.Errorf("author %q content %q", author, content)
	}
	// Its photo is kept: Threads serves media from Instagram's CDN.
	if n := count(t, pool, `SELECT count(*) FROM media WHERE post_id = 'th-WANTED1'`); n != 1 {
		t.Errorf("media rows: %d", n)
	}
	// It has not been judged yet: that is the classifier's job, on its own pass.
	if n := count(t, pool, `SELECT count(*) FROM posts WHERE id='th-WANTED1' AND relevance_checked_at IS NULL`); n != 1 {
		t.Error("the post was judged while being stored")
	}
}

// Pressing Check twice must not make a second draft of the same post.
func TestReadThreadsPostIsIdempotent(t *testing.T) {
	pool, ctx := setup(t)
	svc, fetch := threadsService(t, pool, Page{Payloads: []string{threadsPage}}, nil)
	const link = "https://www.threads.com/@nguoi_dung/post/WANTED1"

	first, err := svc.ReadThreadsPost(ctx, link)
	if err != nil || !first.Created {
		t.Fatalf("first read: %+v %v", first, err)
	}
	second, err := svc.ReadThreadsPost(ctx, link)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if second.Created || second.PostID != first.PostID {
		t.Errorf("second read made %+v", second)
	}
	// The second press did not open the browser at all.
	if len(fetch.calls) != 1 {
		t.Errorf("the browser was opened %d times", len(fetch.calls))
	}
	if n := count(t, pool, `SELECT count(*) FROM posts WHERE id LIKE 'th-%'`); n != 1 {
		t.Errorf("%d drafts stored", n)
	}
}

func TestReadThreadsPostRefusesAnotherSite(t *testing.T) {
	pool, ctx := setup(t)
	svc, fetch := threadsService(t, pool, Page{Payloads: []string{threadsPage}}, nil)

	if _, err := svc.ReadThreadsPost(ctx, "https://www.facebook.com/groups/a"); err == nil {
		t.Fatal("a Facebook address was accepted")
	}
	// Nothing was opened: the address is refused before any browser starts.
	if len(fetch.calls) != 0 {
		t.Errorf("the browser was opened for %v", fetch.calls)
	}
}

// A post that is gone, private, or whose page did not load leaves nothing to analyse.
func TestReadThreadsPostReportsAPostItCannotRead(t *testing.T) {
	pool, ctx := setup(t)
	svc, _ := threadsService(t, pool, Page{Payloads: []string{`{"data":{}}`}}, nil)

	if _, err := svc.ReadThreadsPost(ctx, "https://www.threads.com/@a/post/WANTED1"); err == nil {
		t.Fatal("a missing post was reported as read")
	}
	if n := count(t, pool, `SELECT count(*) FROM posts WHERE id LIKE 'th-%'`); n != 0 {
		t.Errorf("%d drafts stored for a post that could not be read", n)
	}
}

// An account the platform has stopped is reported, not used.
func TestReadThreadsPostReportsALoggedOutAccount(t *testing.T) {
	pool, ctx := setup(t)
	svc, _ := threadsService(t, pool, Page{State: PageLoggedOut}, nil)

	if _, err := svc.ReadThreadsPost(ctx, "https://www.threads.com/@a/post/WANTED1"); err == nil {
		t.Fatal("a logged-out account was reported as read")
	}
}

// Threads is read with a bot account's session, so without one there is nothing to read with.
func TestReadThreadsPostNeedsAnActiveAccount(t *testing.T) {
	pool, ctx := setup(t)
	if _, err := pool.Exec(ctx, `UPDATE bot_accounts SET status = 'paused'`); err != nil {
		t.Fatal(err)
	}
	svc, fetch := threadsService(t, pool, Page{Payloads: []string{threadsPage}}, nil)

	if _, err := svc.ReadThreadsPost(ctx, "https://www.threads.com/@a/post/WANTED1"); err == nil {
		t.Fatal("the post was read without an active account")
	}
	if len(fetch.calls) != 0 {
		t.Errorf("the browser was opened for %v", fetch.calls)
	}
}

// perURLFetcher answers a different page per address, so a session can be good
// on one platform and refused on the other.
type perURLFetcher struct {
	pages map[string]Page
	calls []string
}

func (f *perURLFetcher) Login(context.Context, string, time.Duration) error { return nil }

func (f *perURLFetcher) Fetch(_ context.Context, profileDir, url string) (Page, error) {
	f.calls = append(f.calls, url)
	if p, ok := f.pages[url]; ok {
		return p, nil
	}
	return Page{State: PageOK}, nil
}

// An account may keep its Facebook session and lose its Threads one. The crawler
// reads Facebook and "Check" on a post request reads Threads, so a check that
// stopped at Facebook would call such an account healthy and the post request
// would then fail with no explanation.
func TestCheckBotCatchesAThreadsSessionThatIsGone(t *testing.T) {
	pool, ctx := setup(t)
	fetch := &perURLFetcher{pages: map[string]Page{
		"https://www.facebook.com/": {State: PageOK},
		"https://www.threads.com/":  {State: PageLoggedOut},
	}}
	svc := newService(pool, fetch)

	res, err := svc.CheckBot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.LoggedIn {
		t.Error("the account was reported as logged in although Threads refused it")
	}
	// Both answers are kept, so the editor sees which platform refused it.
	if len(res.Platforms) != 2 || !res.Platforms[0].LoggedIn || res.Platforms[1].LoggedIn {
		t.Errorf("platforms = %+v", res.Platforms)
	}
	if res.Platforms[1].Platform != "threads" {
		t.Errorf("the refusing platform is %q", res.Platforms[1].Platform)
	}
	// The account is stopped, exactly as a crawl finding it would stop it.
	if n := count(t, pool, `SELECT count(*) FROM bot_accounts WHERE id = 1 AND status = 'error'`); n != 1 {
		t.Error("the account was left active although a platform refused it")
	}
}

// Facebook is checked first: an account refused there is stopped without
// opening the second platform.
func TestCheckBotStopsAtTheFirstRefusal(t *testing.T) {
	pool, ctx := setup(t)
	fetch := &perURLFetcher{pages: map[string]Page{
		"https://www.facebook.com/": {State: PageCheckpoint},
	}}
	svc := newService(pool, fetch)

	if _, err := svc.CheckBot(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if len(fetch.calls) != 1 {
		t.Errorf("opened %v, want to stop at the first refusal", fetch.calls)
	}
}

func TestPlatformOfNamesTheSite(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.threads.com/@a/post/ABC12345": "threads",
		"https://www.threads.net/@a":               "threads",
		"https://www.facebook.com/groups/a":        "facebook",
		"https://m.facebook.com/someone":           "facebook",
		"https://fb.com/someone":                   "facebook",
		"https://www.tiktok.com/@a/video/1":        "",
		"https://threads.com.evil.example/@a":      "",
		"not a url":                                "",
	} {
		if got := PlatformOf(raw); got != want {
			t.Errorf("%s → %q, want %q", raw, got, want)
		}
	}
}

// A link nothing here can read must say so at once: opening a browser for it
// would cost half a minute and still fail.
func TestReadThreadsPostRefusesALinkBeforeFetching(t *testing.T) {
	pool, ctx := setup(t)
	svc, fetch := threadsService(t, pool, Page{Payloads: []string{threadsPage}}, nil)

	for _, raw := range []string{
		"https://www.tiktok.com/@a/video/1",
		"https://example.com/post/1",
	} {
		if _, err := svc.ReadThreadsPost(ctx, raw); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
	if len(fetch.calls) != 0 {
		t.Errorf("the browser was opened for %v", fetch.calls)
	}
}

// A platform an editor turned off in Settings is refused, with its own reason.
func TestReadThreadsPostObeysTheSettings(t *testing.T) {
	pool, ctx := setup(t)
	if _, err := pool.Exec(ctx,
		`INSERT INTO settings (key, value) VALUES ('checkPlatforms', '["facebook"]'::jsonb)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value`); err != nil {
		t.Fatal(err)
	}
	svc, fetch := threadsService(t, pool, Page{Payloads: []string{threadsPage}}, nil)

	_, err := svc.ReadThreadsPost(ctx, "https://www.threads.com/@a/post/WANTED1")
	if err == nil {
		t.Fatal("a Threads link was read although Threads is turned off")
	}
	if !strings.Contains(err.Error(), "threads") {
		t.Errorf("the reason does not name the platform: %v", err)
	}
	if len(fetch.calls) != 0 {
		t.Errorf("the browser was opened for %v", fetch.calls)
	}
}

// The admin names a host Facebook (SOURCE_PLATFORMS) to decide whether to ask
// the editor for a bot account, so a host named there and not here left a dead
// end: the admin asked for an account, then this refused the link outright.
func TestPlatformOfNamesEveryFacebookHostTheAdminDoes(t *testing.T) {
	for _, host := range []string{
		"facebook.com", "www.facebook.com", "m.facebook.com", "web.facebook.com",
		"fb.com", "www.fb.com", "fb.watch",
	} {
		if got := PlatformOf("https://" + host + "/some/post"); got != "facebook" {
			t.Errorf("PlatformOf(%q) = %q, want facebook", host, got)
		}
	}
}
