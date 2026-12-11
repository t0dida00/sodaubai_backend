package crawler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/channel"
	"dramadar-backend/internal/db/dbtest"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/notify"
)

// fakeFetcher answers with a fixed page and records what it was asked.
type fakeFetcher struct {
	page  Page
	err   error
	calls []string
}

func (f *fakeFetcher) Login(_ context.Context, profileDir string, _ time.Duration) error {
	f.calls = append(f.calls, "login "+profileDir)
	return f.err
}

func (f *fakeFetcher) Fetch(_ context.Context, profileDir, url string) (Page, error) {
	f.calls = append(f.calls, profileDir+" "+url)
	return f.page, f.err
}

// feedDay is "now" for the tests: 06/12/2026 19:35 Vietnam time, which keeps
// both posts of feedJSON (19:26 and 16:40) inside the crawler's Window.
var feedDay = time.Unix(1796560500, 0)

// newService creates a Service whose "today" is feedDay.
func newService(pool *pgxpool.Pool, b Browser) *Service {
	svc := NewService(pool, b, slog.New(slog.NewTextHandler(io.Discard, nil)), "/profiles", "crawler-test")
	svc.now = func() time.Time { return feedDay }
	// Tests must not wait out the gap the crawler keeps between two channels,
	// nor the real channel and lock limits.
	svc.pause = func(context.Context, time.Duration) {}
	svc.channelTimeout = 300 * time.Millisecond
	svc.lockWait = 300 * time.Millisecond
	return svc
}

func setup(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	pool := dbtest.New(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO bot_accounts (label, secret_ref, status) VALUES ('Bot 1', 'fb/bot-1', 'active'), ('Bot 2', 'fb/bot-2', 'paused')`)
	exec(`INSERT INTO tracked_groups (id, name, url, bot_account_id) VALUES
		('nhom-a', 'Nhóm A', 'https://www.facebook.com/groups/a', 1),
		('nhom-b', 'Nhóm B', 'https://www.facebook.com/groups/b', 1),
		('nhom-c', 'Nhóm C', 'https://www.facebook.com/groups/c', 2),
		('nhom-d', 'Nhóm D', 'https://www.facebook.com/groups/d', NULL)`)
	exec(`UPDATE tracked_groups SET last_crawled_at = now() WHERE id = 'nhom-b'`) // not due yet
	return pool, ctx
}

func count(t *testing.T, pool *pgxpool.Pool, sql string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunOnceStoresNewPostsAsDrafts(t *testing.T) {
	pool, ctx := setup(t)
	fetch := &fakeFetcher{page: Page{Payloads: []string{feedJSON}}}
	svc := newService(pool, fetch)

	res, err := svc.RunOnce(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Only nhom-a: nhom-b is not due, nhom-c's account is paused, nhom-d has no account.
	if len(fetch.calls) != 1 || fetch.calls[0] != "/profiles/fb/bot-1 https://www.facebook.com/groups/a?sorting_setting=CHRONOLOGICAL" {
		t.Fatalf("fetched %v", fetch.calls)
	}
	if res != (Result{Channels: 1, Found: 2, New: 2}) {
		t.Errorf("result = %+v", res)
	}

	var state, origin, url, summary, content, status string
	err = pool.QueryRow(ctx, `SELECT state, origin, url, summary, content, verify_status FROM posts WHERE id = 'fb-1001'`).
		Scan(&state, &origin, &url, &summary, &content, &status)
	if err != nil {
		t.Fatal(err)
	}
	if state != "draft" || origin != "ai" || status != "unverified" || url != "https://www.facebook.com/groups/a/posts/1001/" ||
		summary != "Quán ở Quận 3 tính tiền gấp đôi." || content != "Quán ở Quận 3 tính tiền gấp đôi.\nMọi người cẩn thận." {
		t.Errorf("stored post: state=%s origin=%s status=%s url=%s summary=%q content=%q", state, origin, status, url, summary, content)
	}
	if n := count(t, pool, `SELECT count(*) FROM media WHERE post_id = 'fb-1001'`); n != 2 {
		t.Errorf("media = %d, want 2", n)
	}
	// The author's name is stored ('' when the feed does not give it).
	if n := count(t, pool, `SELECT count(*) FROM posts WHERE (id = 'fb-1001' AND author = 'Không Sợ Chó') OR (id = 'fb-1002' AND author = '')`); n != 2 {
		t.Error("the authors were not stored as read")
	}
	if n := count(t, pool, `SELECT count(*) FROM automation_runs WHERE kind = 'crawl' AND status = 'succeeded' AND items = 2 AND group_id = 'nhom-a'`); n != 1 {
		t.Errorf("succeeded runs = %d, want 1", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM tracked_groups g JOIN bot_accounts b ON b.id = g.bot_account_id
		WHERE g.id = 'nhom-a' AND g.last_crawled_at IS NOT NULL AND b.last_used_at IS NOT NULL`); n != 1 {
		t.Error("the channel and the account were not marked as used")
	}

	// Every crawl reads the same window back, so the same two posts are found again;
	// neither is stored twice.
	group := "nhom-a"
	res, err = svc.RunOnce(ctx, &group)
	if err != nil {
		t.Fatal(err)
	}
	if res != (Result{Channels: 1, Found: 2, New: 0}) || count(t, pool, `SELECT count(*) FROM posts`) != 2 {
		t.Errorf("second pass = %+v, posts = %d", res, count(t, pool, `SELECT count(*) FROM posts`))
	}

	// A pass without -group skips it now: it is no longer due.
	if res, err = svc.RunOnce(ctx, nil); err != nil || res != (Result{}) {
		t.Errorf("third pass = %+v, %v", res, err)
	}
}

func TestRunOnceStopsTheAccountOnCheckpoint(t *testing.T) {
	pool, ctx := setup(t)
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET last_crawled_at = NULL`); err != nil {
		t.Fatal(err)
	}
	fetch := &fakeFetcher{page: Page{State: PageCheckpoint}}
	svc := newService(pool, fetch)
	told := &messages{}
	svc.Notify = notify.NewService(pool, notify.Static(notify.Config{Enabled: true, Token: "t", ChatID: "c", SiteURL: "https://d.example"}), slog.New(slog.NewTextHandler(io.Discard, nil))).WithSender(told)

	res, err := svc.RunOnce(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// nhom-a hits the checkpoint; nhom-b uses the same account and is not even opened.
	if len(fetch.calls) != 1 || res != (Result{Failed: 1}) {
		t.Errorf("calls = %v, result = %+v", fetch.calls, res)
	}
	var status string
	var message *string
	if err := pool.QueryRow(ctx, `SELECT status, status_message FROM bot_accounts WHERE id = 1`).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "checkpoint" || message == nil || *message != checkpointMessage {
		t.Errorf("account: status=%s message=%v", status, message)
	}
	if n := count(t, pool, `SELECT count(*) FROM automation_runs WHERE status = 'failed'`); n != 1 {
		t.Errorf("failed runs = %d, want 1", n)
	}

	// The editors are told once, with the bot, the channel and a link
	if len(told.texts) != 1 || !strings.Contains(told.texts[0], "Bot 1") || !strings.Contains(told.texts[0], "Nhóm A") ||
		!strings.Contains(told.texts[0], "https://d.example/admin/bots") {
		t.Errorf("notifications = %q", told.texts)
	}

	// The stopped account is left alone on the next pass.
	if _, err := svc.RunOnce(ctx, nil); err != nil || len(fetch.calls) != 1 {
		t.Errorf("next pass: calls = %v, err = %v", fetch.calls, err)
	}
}

// messages records notifications instead of sending them.
type messages struct{ texts []string }

func (m *messages) Send(_ context.Context, text string) error {
	m.texts = append(m.texts, text)
	return nil
}

func TestRunOnceLoggedOutAndBrowserErrors(t *testing.T) {
	pool, ctx := setup(t)
	// A browser failure fails the run but leaves the account active.
	broken := &fakeFetcher{err: errors.New("chrome did not start")}
	res, err := newService(pool, broken).RunOnce(ctx, nil)
	if err != nil || res != (Result{Failed: 1}) {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM bot_accounts WHERE id = 1 AND status = 'active'`); n != 1 {
		t.Error("a browser failure must not stop the account")
	}

	// A lost session stops it with status "error". The pass above counted as an attempt
	// (last_crawled_at moved), so the channels are not due again until the next slot: ask
	// for one by name, as "Crawl now" does.
	out := &fakeFetcher{page: Page{State: PageLoggedOut}}
	group := "nhom-a"
	if _, err := newService(pool, out).RunOnce(ctx, &group); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM bot_accounts WHERE id = 1 AND status = 'error' AND status_message IS NOT NULL`); n != 1 {
		t.Error("a lost session must stop the account with status error")
	}
}

func TestRunOncePausedInSettings(t *testing.T) {
	pool, ctx := setup(t)
	if _, err := pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('crawlEnabled', 'false')`); err != nil {
		t.Fatal(err)
	}
	fetch := &fakeFetcher{page: Page{Payloads: []string{feedJSON}}}
	res, err := newService(pool, fetch).RunOnce(ctx, nil)
	if err != nil || len(fetch.calls) != 0 || res != (Result{}) {
		t.Errorf("paused crawl still ran: calls = %v, result = %+v, err = %v", fetch.calls, res, err)
	}
}

// problem returns the status and message of an httpx.Problem, or fails.
func problem(t *testing.T, err error) (int, string) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("error = %v, want a Problem with a message for the editor", err)
	}
	return p.Status, p.Message
}

func TestRequestCrawlFromTheAdmin(t *testing.T) {
	pool, ctx := setup(t)
	fetch := &fakeFetcher{page: Page{Payloads: []string{feedJSON}}}
	svc := newService(pool, fetch)
	requested := func(id string) bool {
		t.Helper()
		return count(t, pool, `SELECT count(*) FROM tracked_groups WHERE crawl_requested_at IS NOT NULL AND id = '`+id+`'`) == 1
	}

	// nhom-b is not due. Asking for it only queues it: nothing is opened yet.
	if err := svc.RequestCrawl(ctx, "nhom-b"); err != nil {
		t.Fatal(err)
	}
	if len(fetch.calls) != 0 || !requested("nhom-b") {
		t.Fatalf("after the request: calls = %v, requested = %v", fetch.calls, requested("nhom-b"))
	}
	select {
	case <-svc.wake:
	default:
		t.Error("the request did not wake the schedule")
	}

	// The next pass takes it first, although it is not due, and clears the request. Both
	// channels read the same window and see the same feed, so the second finds nothing new.
	res, err := svc.RunOnce(ctx, nil)
	if err != nil || res != (Result{Channels: 2, Found: 4, New: 2}) {
		t.Fatalf("pass = %+v, %v", res, err)
	}
	if fetch.calls[0] != "/profiles/fb/bot-1 https://www.facebook.com/groups/b?sorting_setting=CHRONOLOGICAL" || requested("nhom-b") {
		t.Errorf("calls = %v, still requested = %v; want the requested channel first, then cleared", fetch.calls, requested("nhom-b"))
	}
	// It is not crawled again by itself.
	if res, err = svc.RunOnce(ctx, nil); err != nil || res != (Result{}) {
		t.Errorf("next pass = %+v, %v", res, err)
	}

	for id, want := range map[string]string{
		"nhom-c":   `The bot account "Bot 2" is not active`, // paused account
		"nhom-d":   msgNoTarget,                             // no account
		"khong-co": msgNoTarget,                             // unknown channel
	} {
		if status, msg := problem(t, svc.RequestCrawl(ctx, id)); status != 422 || msg != want {
			t.Errorf("%s: %d %q, want 422 %q", id, status, msg, want)
		}
	}

	// A requested crawl that fails is over too: the request is cleared, the run says why.
	fetch.page = Page{State: PageCheckpoint}
	if err := svc.RequestCrawl(ctx, "nhom-a"); err != nil {
		t.Fatal(err)
	}
	if res, err = svc.RunOnce(ctx, nil); err != nil || res != (Result{Failed: 1}) || requested("nhom-a") {
		t.Errorf("failed pass = %+v, %v, still requested = %v", res, err, requested("nhom-a"))
	}
	var message string
	if err := pool.QueryRow(ctx, `SELECT message FROM automation_runs WHERE group_id = 'nhom-a' AND status = 'failed'`).Scan(&message); err != nil || message != checkpointMessage {
		t.Errorf("run message = %q, %v", message, err)
	}

	// Paused in the settings: nothing is queued.
	if _, err := pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('crawlEnabled', 'false')`); err != nil {
		t.Fatal(err)
	}
	if status, msg := problem(t, svc.RequestCrawl(ctx, "nhom-b")); status != 409 || msg != msgPaused || requested("nhom-b") {
		t.Errorf("paused: %d %q, requested = %v", status, msg, requested("nhom-b"))
	}
}

func TestLoginBotFromTheAdmin(t *testing.T) {
	pool, ctx := setup(t)
	fetch := &fakeFetcher{}
	svc := newService(pool, fetch)

	if err := svc.LoginBot(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if len(fetch.calls) != 1 || fetch.calls[0] != "login /profiles/fb/bot-2" {
		t.Errorf("calls = %v, want the login window on the account's own profile", fetch.calls)
	}

	if status, msg := problem(t, svc.LoginBot(ctx, 99)); status != 404 || msg != msgBotNotFound {
		t.Errorf("unknown account: %d %q", status, msg)
	}
	fetch.err = ErrLoginNotFinished
	if status, msg := problem(t, svc.LoginBot(ctx, 2)); status != 409 || msg != msgLoginAborted {
		t.Errorf("window closed: %d %q", status, msg)
	}

	// A crawl pass holds the browser alone: no login window may open beside it.
	svc.busy.Lock()
	if status, msg := problem(t, svc.LoginBot(ctx, 2)); status != 409 || msg != msgBusy {
		t.Errorf("busy: %d %q", status, msg)
	}
	svc.busy.Unlock()
}

// Several accounts can be logged in side by side, but one profile is never
// opened twice and no more than MaxLoginWindows stand open together.
func TestSeveralAccountsLogInAtOnce(t *testing.T) {
	pool, ctx := setup(t)
	// The window stays open until the test lets it go, so logins overlap.
	release := make(chan struct{})
	fetch := &blockingFetcher{started: make(chan string, MaxLoginWindows+2), release: release}
	svc := newService(pool, fetch)

	// Two accounts at the same time: both windows open.
	done := make(chan error, 2)
	go func() { done <- svc.LoginBot(ctx, 1) }()
	<-fetch.started
	go func() { done <- svc.LoginBot(ctx, 2) }()
	<-fetch.started

	// The same account again, while its window is open, is refused.
	if status, msg := problem(t, svc.LoginBot(ctx, 2)); status != 409 || msg != msgLoginOpen {
		t.Errorf("the same account twice: %d %q", status, msg)
	}

	// A crawl pass cannot start while a login window is open.
	if svc.busy.TryLock() {
		svc.busy.Unlock()
		t.Error("a crawl pass started while a login window was open")
	}

	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Errorf("login: %v", err)
		}
	}

	// Once both windows are gone, a pass can run again.
	if !svc.busy.TryLock() {
		t.Error("the crawler stayed blocked after the login windows closed")
	}
	svc.busy.Unlock()
}

// The cap: once MaxLoginWindows are open, the next account is turned away.
func TestLoginWindowsAreCapped(t *testing.T) {
	pool, ctx := setup(t)
	release := make(chan struct{})
	fetch := &blockingFetcher{started: make(chan string, MaxLoginWindows+2), release: release}
	svc := newService(pool, fetch)

	// Fill every window with a profile of its own, standing in for that many accounts.
	for i := range MaxLoginWindows {
		dir := fmt.Sprintf("/profiles/fb/filler-%d", i)
		if err := svc.claimWindow(dir); err != nil {
			t.Fatalf("filling window %d: %v", i, err)
		}
	}
	if status, msg := problem(t, svc.LoginBot(ctx, 1)); status != 409 || msg != msgTooManyLogin {
		t.Errorf("over the cap: %d %q", status, msg)
	}

	// Freeing one lets the next account in.
	svc.releaseWindow("/profiles/fb/filler-0")
	go func() { _ = svc.LoginBot(ctx, 1) }()
	select {
	case <-fetch.started:
	case <-time.After(2 * time.Second):
		t.Error("the freed window was not taken")
	}
	close(release)
}

// blockingFetcher holds each login window open until release is closed, so a
// test can have several of them on screen at the same time.
type blockingFetcher struct {
	started chan string
	release chan struct{}
}

func (f *blockingFetcher) Login(ctx context.Context, profileDir string, _ time.Duration) error {
	f.started <- profileDir
	select {
	case <-f.release:
	case <-ctx.Done():
	}
	return nil
}

func (f *blockingFetcher) Fetch(context.Context, string, string) (Page, error) { return Page{}, nil }

// Two accounts read at the same time; one account reads its channels one after
// another.
func TestAccountsCrawlSideBySide(t *testing.T) {
	pool, ctx := setup(t)
	// Bot 2 gets an account of its own and a second channel, so both accounts have two.
	if _, err := pool.Exec(ctx, `UPDATE bot_accounts SET status = 'active' WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET bot_account_id = 2, last_crawled_at = NULL WHERE id = 'nhom-d'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET last_crawled_at = NULL WHERE id = 'nhom-b'`); err != nil {
		t.Fatal(err)
	}

	fetch := &overlapFetcher{hold: 150 * time.Millisecond, profiles: map[string]int{}}
	svc := newService(pool, fetch)

	if _, err := svc.RunOnce(ctx, nil); err != nil {
		t.Fatal(err)
	}

	// Each account opened both of its channels, and never two of them at once.
	if fetch.maxPerProfile() != 1 {
		t.Errorf("an account read %d channels at once, want 1", fetch.maxPerProfile())
	}
	// The two accounts did overlap: that is what makes the pass parallel.
	if !fetch.overlapped {
		t.Error("the two accounts never read at the same time")
	}
	if n := count(t, pool, `SELECT count(*) FROM automation_runs WHERE kind = 'crawl' AND status = 'succeeded'`); n != 4 {
		t.Errorf("successful runs = %d, want 4 (two channels for each of the two accounts)", n)
	}
}

// overlapFetcher records how many channels each profile reads at once, and
// whether two different profiles ever read together.
type overlapFetcher struct {
	hold time.Duration

	mu         sync.Mutex
	profiles   map[string]int // channels open right now, per profile
	peak       int            // the most one profile ever had open
	live       int            // channels open right now, all profiles
	overlapped bool           // two profiles read at the same time
}

func (f *overlapFetcher) Login(context.Context, string, time.Duration) error { return nil }

func (f *overlapFetcher) Fetch(ctx context.Context, profileDir, _ string) (Page, error) {
	f.mu.Lock()
	f.profiles[profileDir]++
	f.live++
	if f.profiles[profileDir] > f.peak {
		f.peak = f.profiles[profileDir]
	}
	if f.live > 1 {
		f.overlapped = true
	}
	f.mu.Unlock()

	select {
	case <-time.After(f.hold):
	case <-ctx.Done():
	}

	f.mu.Lock()
	f.profiles[profileDir]--
	f.live--
	f.mu.Unlock()
	return Page{Payloads: []string{feedJSON}}, nil
}

func (f *overlapFetcher) maxPerProfile() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peak
}

// A channel whose browser never answers is given up on, and the pass carries on.
func TestAChannelThatHangsIsGivenUp(t *testing.T) {
	pool, ctx := setup(t)
	// The fetch blocks until its context is done, as a hung browser would.
	svc := newService(pool, &hangingFetcher{})
	group := "nhom-a"

	done := make(chan Result, 1)
	go func() {
		res, err := svc.RunOnce(ctx, &group)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()

	select {
	case res := <-done:
		if res.Failed != 1 || res.Channels != 0 {
			t.Errorf("result = %+v, want the channel counted as failed", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not give up on the hung channel")
	}

	// It is recorded as a failed run, so the admin shows why.
	if n := count(t, pool, `SELECT count(*) FROM automation_runs WHERE kind = 'crawl' AND status = 'failed'`); n != 1 {
		t.Errorf("failed runs = %d, want 1", n)
	}
}

// A channel given up on says so, instead of the general browser-error note:
// cancelling the context makes the browser fail with "context canceled", which
// would otherwise be shown to editors as a connection problem.
func TestAGivenUpChannelSaysItRanOutOfTime(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &hangingFetcher{})
	group := "nhom-a"

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := svc.RunOnce(ctx, &group); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not give up on the hung channel")
	}

	var message string
	if err := pool.QueryRow(ctx,
		`SELECT coalesce(message, '') FROM automation_runs WHERE kind = 'crawl' AND status = 'failed'`,
	).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if message != timedOutMessage {
		t.Errorf("message = %q, want the timeout message", message)
	}
}

// A pass does not wait for ever on a login window that nobody closes.
func TestAPassGivesUpOnAStuckLoginWindow(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{})
	// A login window that is never released: the read side stays held.
	svc.busy.RLock()
	defer svc.busy.RUnlock()

	done := make(chan Result, 1)
	go func() {
		res, err := svc.RunOnce(ctx, nil)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()

	select {
	case res := <-done:
		if res != (Result{}) {
			t.Errorf("result = %+v, want an empty pass", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the pass waited for the browser for ever")
	}
}

// "Cancel" stops a crawl that is already reading a channel, instead of leaving
// the editor to wait out ChannelTimeout.
func TestCancelAllStopsARunningCrawl(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &hangingFetcher{})
	// Long enough that the test fails if the cancel does not land.
	svc.channelTimeout = 30 * time.Second
	group := "nhom-a"

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := svc.RunOnce(ctx, &group); err != nil {
			t.Error(err)
		}
	}()

	// Wait until the crawl is on the books, then stop it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		svc.runningMu.Lock()
		_, running := svc.running[group]
		svc.runningMu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the crawl never registered itself as running")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := svc.CancelAll(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the crawl kept going after it was cancelled")
	}

	// Recorded apart from a crawl that broke by itself.
	var status, message string
	if err := pool.QueryRow(ctx,
		`SELECT status, coalesce(message, '') FROM automation_runs WHERE kind = 'crawl' ORDER BY id DESC LIMIT 1`,
	).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" {
		t.Errorf("status = %q, want cancelled", status)
	}
	if message != cancelledMessage {
		t.Errorf("message = %q, want the cancelled message", message)
	}
}

// Cancelling a queued channel takes it out of the queue, so the next pass
// leaves it alone.
func TestCancelAllClearsAQueuedCrawl(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{})
	group := "nhom-a"

	q := sqlc.New(pool)
	if err := q.RequestCrawl(ctx, group); err != nil {
		t.Fatal(err)
	}
	stopped, err := svc.CancelAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stopped != 1 {
		t.Errorf("stopped = %d, want 1", stopped)
	}

	if n := count(t, pool, `SELECT count(*) FROM tracked_groups WHERE crawl_requested_at IS NOT NULL`); n != 0 {
		t.Errorf("queued channels = %d, want 0", n)
	}
}

// The browser is free as soon as the crawls are cancelled: the pass must not
// sit out its gap before the next channel, or a login goes on being refused
// with "A crawl is running" for minutes after the button was pressed.
func TestCancelAllFreesTheBrowserAtOnce(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &hangingFetcher{})
	svc.channelTimeout = 30 * time.Second
	// The real gap between two channels, so the test fails if the pass waits it out.
	svc.pause = sleep

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := svc.RunOnce(ctx, nil); err != nil {
			t.Error(err)
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		svc.runningMu.Lock()
		n := len(svc.running)
		svc.runningMu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no crawl registered itself as running")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := svc.CancelAll(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass kept the browser after every crawl was cancelled")
	}
	// A login would be accepted now: the pass has let go of the browser.
	if !svc.busy.TryLock() {
		t.Fatal("the browser is still held, so logging a bot in would be refused")
	}
	svc.busy.Unlock()
}

// With nothing queued or running, "Cancel all" stops nothing and says so.
func TestCancelAllStopsNothingWhenIdle(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{})

	stopped, err := svc.CancelAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stopped != 0 {
		t.Errorf("stopped = %d, want 0", stopped)
	}
}

// The Channels table's "Last crawled" and the crawl log's row describe the
// same crawl, so they must not disagree: the column is written when the run
// ends, not when the feed had been read (which left it minutes ahead).
func TestLastCrawledMatchesTheRunItBelongsTo(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{page: Page{State: PageOK, Payloads: []string{feedJSON}}})
	group := "nhom-a"

	if _, err := svc.RunOnce(ctx, &group); err != nil {
		t.Fatal(err)
	}

	var lastCrawled, finished time.Time
	if err := pool.QueryRow(ctx, `SELECT last_crawled_at FROM tracked_groups WHERE id = $1`, group).Scan(&lastCrawled); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT finished_at FROM automation_runs WHERE kind = 'crawl' AND group_id = $1 ORDER BY id DESC LIMIT 1`, group,
	).Scan(&finished); err != nil {
		t.Fatal(err)
	}
	// Both are written as the run ends, so they land within the same moment.
	if d := finished.Sub(lastCrawled); d > time.Second || d < -time.Second {
		t.Errorf("last_crawled_at and the run's finished_at are %v apart", d)
	}
}

// A channel whose crawl failed still counts as tried: the schedule looks at
// this column, and a pass runs every minute, so leaving it behind would retry
// a broken channel all through its two-hour slot and crowd out the others.
func TestAFailedCrawlStillCountsAsTried(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{err: errors.New("the browser died")})
	group := "nhom-a"

	if _, err := svc.RunOnce(ctx, &group); err != nil {
		t.Fatal(err)
	}

	if n := count(t, pool, `SELECT count(*) FROM tracked_groups WHERE id = 'nhom-a' AND last_crawled_at IS NOT NULL`); n != 1 {
		t.Error("a failed crawl left the channel due again, so it would be retried every minute")
	}
}

// "Check login" answers the question an editor would otherwise have to wait
// for a crawl to learn: is this account's stored session still good?
func TestCheckBotReportsALiveSession(t *testing.T) {
	pool, ctx := setup(t)
	fetch := &fakeFetcher{page: Page{State: PageOK}}
	svc := newService(pool, fetch)

	res, err := svc.CheckBot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !res.LoggedIn || res.Message != msgCheckOK {
		t.Errorf("res = %+v, want a live session", res)
	}
	// Both platforms' own pages, with that account's profile; nothing is crawled. One
	// session serves both, and a crawl reads Facebook while "Check" on a post request
	// reads Threads, so either can be the one refused.
	if len(fetch.calls) != 2 ||
		!strings.HasSuffix(fetch.calls[0], " https://www.facebook.com/") ||
		!strings.HasSuffix(fetch.calls[1], " https://www.threads.com/") {
		t.Errorf("calls = %v, want the home page of each platform", fetch.calls)
	}
	if len(res.Platforms) != 2 || res.Platforms[0].Platform != "facebook" || res.Platforms[1].Platform != "threads" {
		t.Errorf("platforms = %+v", res.Platforms)
	}
	for _, p := range res.Platforms {
		if !p.LoggedIn {
			t.Errorf("%s reported as logged out", p.Platform)
		}
	}
	// An account that answers is left exactly as it was.
	if n := count(t, pool, `SELECT count(*) FROM bot_accounts WHERE id = 1 AND status = 'active'`); n != 1 {
		t.Error("the account's status was changed by a check")
	}
}

// A session that is gone stops the account, as a crawl finding it would, so
// the admin and the next pass agree about it.
func TestCheckBotStopsAnAccountThatIsLoggedOut(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{page: Page{State: PageLoggedOut}})

	res, err := svc.CheckBot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.LoggedIn || res.Status != "error" {
		t.Errorf("res = %+v, want a stopped account", res)
	}
	var status, message string
	if err := pool.QueryRow(ctx, `SELECT status, coalesce(status_message, '') FROM bot_accounts WHERE id = 1`).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != "error" || message != msgCheckLoggedOut {
		t.Errorf("account = %s/%q, want error with the logged-out message", status, message)
	}
}

// A checkpoint is its own status: the crawler never works around one.
func TestCheckBotReportsACheckpoint(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{page: Page{State: PageCheckpoint}})

	res, err := svc.CheckBot(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.LoggedIn || res.Status != "checkpoint" {
		t.Errorf("res = %+v, want a checkpoint", res)
	}
	if n := count(t, pool, `SELECT count(*) FROM bot_accounts WHERE id = 1 AND status = 'checkpoint'`); n != 1 {
		t.Error("the account was not put on checkpoint")
	}
}

// A check must end by itself when the browser hangs: there is no pass behind
// it, so nothing else would ever stop it.
func TestCheckBotGivesUpOnAHungBrowser(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &hangingFetcher{})

	done := make(chan struct{})
	go func() {
		defer close(done)
		// Its own deadline, shortened here so the test does not wait out CheckWait.
		short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		if _, err := svc.CheckBot(short, 1); err == nil {
			t.Error("a hung browser was reported as a successful check")
		}
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the check never gave up on the hung browser")
	}
}

// A check waits for a crawl like a login does: one browser at a time.
func TestCheckBotIsRefusedWhileAPassRuns(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{page: Page{State: PageOK}})
	svc.busy.Lock()
	defer svc.busy.Unlock()

	_, err := svc.CheckBot(ctx, 1)
	if err == nil || !strings.Contains(err.Error(), msgBusy) {
		t.Errorf("err = %v, want the busy message", err)
	}
}

// hangingFetcher never answers: it returns only once its context is done.
type hangingFetcher struct{}

func (hangingFetcher) Login(ctx context.Context, _ string, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}

func (hangingFetcher) Fetch(ctx context.Context, _, _ string) (Page, error) {
	<-ctx.Done()
	return Page{}, ctx.Err()
}

// A channel never crawled before reads the same window as any other: the last
// three hours, not its whole feed.
func TestANewChannelReadsTheWindow(t *testing.T) {
	pool, ctx := setup(t)
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.FixedZone("ICT", 7*3600))
	feed := fmt.Sprintf(`[{"post_id":"1","message":{"text":"Vừa xong"},"creation_time":%d},
		{"post_id":"2","message":{"text":"Hơn hai tiếng trước"},"creation_time":%d},
		{"post_id":"3","message":{"text":"Sáng nay"},"creation_time":%d},
		{"post_id":"4","message":{"text":"Tuần trước"},"creation_time":%d}]`,
		now.Add(-10*time.Minute).Unix(), now.Add(-2*time.Hour-30*time.Minute).Unix(),
		now.Add(-8*time.Hour).Unix(), now.AddDate(0, 0, -7).Unix())
	svc := newService(pool, &fakeFetcher{page: Page{Payloads: []string{feed}}})
	svc.now = func() time.Time { return now }

	group := "nhom-a"
	res, err := svc.RunOnce(ctx, &group)
	if err != nil || res != (Result{Channels: 1, Found: 2, New: 2}) {
		t.Fatalf("result = %+v, %v; want the two posts of the last three hours", res, err)
	}
	var ids string
	if err := pool.QueryRow(ctx, `SELECT string_agg(id, ',' ORDER BY id) FROM posts`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if ids != "fb-1,fb-2" {
		t.Errorf("stored posts = %s, want fb-1,fb-2", ids)
	}
	// The crawl still counts as done: the channel is marked as crawled.
	if n := count(t, pool, `SELECT count(*) FROM tracked_groups WHERE id = 'nhom-a' AND last_crawled_at IS NOT NULL`); n != 1 {
		t.Error("the channel was not marked as crawled")
	}
}

// A channel crawled recently reads the same window too, so a post written just
// before the previous crawl is seen again (and not stored twice). The window is
// wider than the interval on purpose: a missed pass leaves no gap.
func TestACrawledChannelReadsTheSameWindow(t *testing.T) {
	pool, ctx := setup(t)
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.FixedZone("ICT", 7*3600))
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET last_crawled_at = $1 WHERE id = 'nhom-a'`, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	feed := fmt.Sprintf(`[{"post_id":"1","message":{"text":"Vừa xong"},"creation_time":%d},
		{"post_id":"2","message":{"text":"Trước lần quét trước"},"creation_time":%d},
		{"post_id":"3","message":{"text":"Ngoài khoảng"},"creation_time":%d}]`,
		now.Add(-10*time.Minute).Unix(), now.Add(-time.Hour-30*time.Minute).Unix(), now.Add(-4*time.Hour).Unix())
	svc := newService(pool, &fakeFetcher{page: Page{Payloads: []string{feed}}})
	svc.now = func() time.Time { return now }

	group := "nhom-a"
	res, err := svc.RunOnce(ctx, &group)
	if err != nil || res != (Result{Channels: 1, Found: 2, New: 2}) {
		t.Fatalf("result = %+v, %v; want the two posts of the last three hours", res, err)
	}
	var ids string
	if err := pool.QueryRow(ctx, `SELECT string_agg(id, ',' ORDER BY id) FROM posts`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if ids != "fb-1,fb-2" {
		t.Errorf("stored posts = %s, want fb-1,fb-2", ids)
	}
}

func TestSinceWindow(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.FixedZone("ICT", 7*3600))
	at := func(d time.Duration) *time.Time { t := now.Add(d); return &t }
	for name, c := range map[string]struct {
		last *time.Time
		want time.Time
	}{
		// Every crawl reads the same window, whatever the previous one did
		"never crawled": {nil, now.Add(-Window)},
		"an hour ago":   {at(-time.Hour), now.Add(-Window)},
		"a minute ago":  {at(-time.Minute), now.Add(-Window)},
		"days ago":      {at(-72 * time.Hour), now.Add(-Window)},
		"just now":      {at(0), now.Add(-Window)},
	} {
		if got := since(c.last, now); !got.Equal(c.want) {
			t.Errorf("%s: since = %s, want %s", name, got, c.want)
		}
	}
}

func TestLoopCrawlsDueChannelsAndKeepsTheHeartbeat(t *testing.T) {
	pool, _ := setup(t)
	fetch := &fakeFetcher{page: Page{Payloads: []string{feedJSON}}}
	svc := newService(pool, fetch)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Loop(ctx, svc, 20*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	// Several ticks pass: the due channel is crawled once, then it is not due any more.
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Loop did not stop when its context was cancelled")
	}

	if n := count(t, pool, `SELECT count(*) FROM automation_runs WHERE kind = 'crawl' AND group_id = 'nhom-a' AND status = 'succeeded'`); n != 1 {
		t.Errorf("runs of the due channel = %d, want 1", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM posts`); n != 2 {
		t.Errorf("posts = %d, want 2", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM worker_heartbeats WHERE worker_id = 'crawler-test' AND kind = 'crawler'`); n != 1 {
		t.Errorf("heartbeats = %d, want 1", n)
	}
}

// The admin's channel list shows where a crawl stands: queued, running, then its outcome.
func TestChannelListShowsCrawlProgress(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{page: Page{Payloads: []string{feedJSON}}})
	find := func() channel.Channel {
		t.Helper()
		list, err := channel.NewService(pool).List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list {
			if c.ID == "nhom-b" {
				return c
			}
		}
		t.Fatal("nhom-b is not listed")
		return channel.Channel{}
	}

	if c := find(); c.CrawlState != nil || c.LastCrawl != nil {
		t.Fatalf("before: state = %v, last = %+v", c.CrawlState, c.LastCrawl)
	}
	if err := svc.RequestCrawl(ctx, "nhom-b"); err != nil {
		t.Fatal(err)
	}
	if c := find(); c.CrawlState == nil || *c.CrawlState != "queued" {
		t.Errorf("after the request: state = %v, want queued", c.CrawlState)
	}

	// While the crawler reads the channel its run is "running".
	if _, err := pool.Exec(ctx, `INSERT INTO automation_runs (kind, status, group_id) VALUES ('crawl', 'running', 'nhom-b')`); err != nil {
		t.Fatal(err)
	}
	if c := find(); c.CrawlState == nil || *c.CrawlState != "running" || c.LastCrawl != nil {
		t.Errorf("while running: state = %v, last = %+v", c.CrawlState, c.LastCrawl)
	}
	// A run left "running" by a crawler that stopped mid-crawl is not shown as in progress for ever.
	if _, err := pool.Exec(ctx, `UPDATE automation_runs SET started_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	if c := find(); c.CrawlState == nil || *c.CrawlState != "queued" {
		t.Errorf("stale run: state = %v, want queued (still requested)", c.CrawlState)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM automation_runs`); err != nil {
		t.Fatal(err)
	}

	// nhom-b was crawled in setup; read its whole feed, so the crawl has something to store
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET last_crawled_at = NULL WHERE id = 'nhom-b'`); err != nil {
		t.Fatal(err)
	}
	group := "nhom-b"
	if _, err := svc.RunOnce(ctx, &group); err != nil {
		t.Fatal(err)
	}
	c := find()
	if c.CrawlState != nil || c.LastCrawl == nil || c.LastCrawl.Status != "succeeded" || c.LastCrawl.New != 2 || c.LastCrawl.Message != nil {
		t.Errorf("after the crawl: state = %v, last = %+v", c.CrawlState, c.LastCrawl)
	}
}

// A post stored before its author was known gets the name when crawled again,
// without counting as new; a name already stored is not replaced.
func TestCrawlingAgainFillsAMissingAuthor(t *testing.T) {
	pool, ctx := setup(t)
	svc := newService(pool, &fakeFetcher{page: Page{Payloads: []string{feedJSON}}})
	group := "nhom-a"
	if _, err := svc.RunOnce(ctx, &group); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE posts SET author = CASE id WHEN 'fb-1001' THEN '' ELSE 'Tên đã lưu' END`); err != nil {
		t.Fatal(err)
	}
	// The feed's posts span several hours, further back than one crawl's overlap: read them all again
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET last_crawled_at = NULL WHERE id = 'nhom-a'`); err != nil {
		t.Fatal(err)
	}
	res, err := svc.RunOnce(ctx, &group)
	if err != nil || res.New != 0 {
		t.Fatalf("second crawl: %+v, %v", res, err)
	}
	if n := count(t, pool, `SELECT count(*) FROM posts WHERE (id = 'fb-1001' AND author = 'Không Sợ Chó') OR (id = 'fb-1002' AND author = 'Tên đã lưu')`); n != 2 {
		t.Error("the missing author was not filled, or a stored one was replaced")
	}
}

// The schedule runs around the clock, each channel on its own interval
// counted from midnight Vietnam time.
func TestScheduleRunsRoundTheClockOnTheInterval(t *testing.T) {
	pool, ctx := setup(t)
	vn := time.FixedZone("ICT", 7*3600)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 8, h, m, 0, 0, vn) }
	set := func(id string, crawled *time.Time, minutes int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET last_crawled_at = $2, crawl_interval = make_interval(mins => $3) WHERE id = $1`, id, crawled, minutes); err != nil {
			t.Fatal(err)
		}
	}
	due := func(now time.Time) []string {
		t.Helper()
		rows, err := sqlc.New(pool).ListCrawlTargets(ctx, sqlc.ListCrawlTargetsParams{OnlyDue: true, At: now})
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		slices.Sort(ids)
		return ids
	}
	check := func(label string, now time.Time, want ...string) {
		t.Helper()
		if got := due(now); !slices.Equal(got, want) {
			t.Errorf("%s: due = %v, want %v", label, got, want)
		}
	}

	// Only nhom-a and nhom-b are followed here
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET active = false WHERE id = 'nhom-c'`); err != nil {
		t.Fatal(err)
	}

	// nhom-a: every two hours (the default), never crawled. nhom-b: every 30 minutes, crawled yesterday evening.
	yesterday := at(0, 0).Add(-5 * time.Hour)
	set("nhom-a", nil, 120)
	set("nhom-b", &yesterday, 30)
	check("the small hours are no longer quiet: both are due at 02:00", at(2, 0), "nhom-a", "nhom-b")

	// Both crawled a little after 02:00
	crawled := at(2, 3)
	set("nhom-a", &crawled, 120)
	set("nhom-b", &crawled, 30)
	check("not again within the interval", at(2, 29))
	check("the 30-minute channel at 02:30", at(2, 30), "nhom-b")
	check("the two-hour channel at 04:00, counted from midnight and not from when it ran", at(4, 0), "nhom-a", "nhom-b")
	// Twelve slots a day for the default interval: 00:00, 02:00, ... 22:00
	check("and again at 22:00", at(22, 0), "nhom-a", "nhom-b")

	// A crawl asked for by an editor runs even within the interval, when nothing is due
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET crawl_requested_at = now() WHERE id = 'nhom-a'`); err != nil {
		t.Fatal(err)
	}
	check("asked for before its next slot", at(2, 29), "nhom-a")
}

func TestSourceAddresses(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.facebook.com/groups/reviewsaigon":         sourceGroup,
		"https://facebook.com/groups/123456/?ref=share":        sourceGroup,
		"https://m.facebook.com/groups/abc":                    sourceGroup,
		"https://www.facebook.com/khongsocho.official":         sourceTimeline,
		"https://www.facebook.com/somepage/":                   sourceTimeline,
		"https://www.facebook.com/profile.php?id=100012345":    sourceTimeline,
		"https://www.facebook.com/people/Some-Name/100012345/": sourceTimeline,
		"https://www.facebook.com/p/Some-Name-100012345/":      sourceTimeline,
		"http://www.facebook.com/groups/abc":                   sourceNone,
		"https://www.facebook.com/groups/":                     sourceNone,
		"https://www.facebook.com/":                            sourceNone,
		"https://www.facebook.com/settings":                    sourceNone,
		"https://www.facebook.com/messages":                    sourceNone,
		"https://www.facebook.com/logout.php":                  sourceNone,
		"https://www.facebook.com/somepage?sk=about":           sourceNone,
		"https://www.facebook.com/somepage/about":              sourceNone,
		"https://www.facebook.com/profile.php?id=1&sk=friends": sourceNone,
		"https://www.facebook.com/profile.php?id=abc":          sourceNone,
		"https://www.facebook.com/abc":                         sourceNone, // user names have 5 characters or more
		"https://facebook.com.evil.example/groups/abc":         sourceNone,
		"https://user@www.facebook.com/groups/abc":             sourceNone,
		"https://www.facebook.com:8443/groups/abc":             sourceNone,
		"https://169.254.169.254/groups/abc":                   sourceNone,
		"https://intranet.local/somepage":                      sourceNone,
	} {
		if got := sourceKind(raw); got != want {
			t.Errorf("sourceKind(%q) = %q, want %q", raw, got, want)
		}
		if IsSourceURL(raw) != (want != sourceNone) {
			t.Errorf("IsSourceURL(%q) disagrees with sourceKind", raw)
		}
	}
}

func TestFeedAndPostAddresses(t *testing.T) {
	for _, c := range []struct{ channel, feed, post string }{
		{"https://www.facebook.com/groups/abc", "https://www.facebook.com/groups/abc?sorting_setting=CHRONOLOGICAL", "https://www.facebook.com/groups/abc/posts/77/"},
		{"https://www.facebook.com/somepage/", "https://www.facebook.com/somepage/", "https://www.facebook.com/somepage/posts/77/"},
		{"https://m.facebook.com/profile.php?id=1000", "https://m.facebook.com/profile.php?id=1000", "https://www.facebook.com/1000/posts/77/"},
		{"https://www.facebook.com/people/Some-Name/1000/", "https://www.facebook.com/people/Some-Name/1000/", "https://www.facebook.com/1000/posts/77/"},
		{"https://www.facebook.com/p/Some-Name-1000/", "https://www.facebook.com/p/Some-Name-1000/", "https://www.facebook.com/1000/posts/77/"},
	} {
		if got := feedURL(c.channel); got != c.feed {
			t.Errorf("feedURL(%q) = %q, want %q", c.channel, got, c.feed)
		}
		if got := postURL(c.channel, "77"); got != c.post {
			t.Errorf("postURL(%q) = %q, want %q", c.channel, got, c.post)
		}
	}
}

func TestMediaOutsideThePlatformIsDropped(t *testing.T) {
	pool, ctx := setup(t)
	day := time.Date(2026, 12, 8, 9, 0, 0, 0, time.FixedZone("ICT", 7*3600))
	feed := fmt.Sprintf(`[{"post_id":"1","message":{"text":"Ảnh lạ"},"creation_time":%d,"attachments":[
		{"media":{"__typename":"Photo","id":"p1","image":{"uri":"https://scontent.test.fbcdn.net/ok.jpg","width":10,"height":10}}},
		{"media":{"__typename":"Photo","id":"p2","image":{"uri":"https://tracker.evil.example/pixel.jpg","width":10,"height":10}}}]}]`,
		day.Unix())
	svc := newService(pool, &fakeFetcher{page: Page{Payloads: []string{feed}}})
	svc.now = func() time.Time { return day }
	group := "nhom-a"
	if _, err := svc.RunOnce(ctx, &group); err != nil {
		t.Fatal(err)
	}
	var srcs string
	if err := pool.QueryRow(ctx, `SELECT string_agg(src, ',') FROM media WHERE post_id = 'fb-1'`).Scan(&srcs); err != nil {
		t.Fatal(err)
	}
	if srcs != "https://scontent.test.fbcdn.net/ok.jpg" {
		t.Errorf("media kept = %s, want only the platform's", srcs)
	}
}

func TestChannelOutsideFacebookIsNotOpened(t *testing.T) {
	pool, ctx := setup(t)
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET url = 'http://169.254.169.254/latest' WHERE id = 'nhom-a'`); err != nil {
		t.Fatal(err)
	}
	fetch := &fakeFetcher{}
	svc := newService(pool, fetch)
	group := "nhom-a"
	res, err := svc.RunOnce(ctx, &group)
	if err != nil || res.Failed != 1 || len(fetch.calls) != 0 {
		t.Errorf("result %+v, %v, fetched %v; want a failed crawl and no page opened", res, err, fetch.calls)
	}
}

func TestAChannelThatIsNotAGroupSaysSo(t *testing.T) {
	pool, ctx := setup(t)
	if _, err := pool.Exec(ctx, `UPDATE tracked_groups SET url = 'https://www.facebook.com/settings' WHERE id = 'nhom-a'`); err != nil {
		t.Fatal(err)
	}
	fetch := &fakeFetcher{}
	res, err := newService(pool, fetch).RunOnce(ctx, nil)
	if err != nil || res != (Result{Failed: 1}) || len(fetch.calls) != 0 {
		t.Fatalf("result = %+v, %v; browser opened %d times, want 0", res, err, len(fetch.calls))
	}
	var message string
	if err := pool.QueryRow(ctx, `SELECT message FROM automation_runs WHERE group_id = 'nhom-a' AND status = 'failed'`).Scan(&message); err != nil || message != notGroupMessage {
		t.Errorf("run message = %q, %v; want the not-a-group message", message, err)
	}
}

func TestRequestCrawlAllFromTheAdmin(t *testing.T) {
	pool, ctx := setup(t)
	fetch := &fakeFetcher{page: Page{Payloads: []string{feedJSON}}}
	svc := newService(pool, fetch)

	// Every tracked channel with an active account, due or not (nhom-b is not due);
	// nhom-c's account is paused and nhom-d has none, so neither is queued.
	n, err := svc.RequestCrawlAll(ctx)
	if err != nil || n != 2 {
		t.Fatalf("RequestCrawlAll = %d, %v; want 2", n, err)
	}
	if ids := requestedIDs(t, pool); !slices.Equal(ids, []string{"nhom-a", "nhom-b"}) {
		t.Errorf("queued = %v", ids)
	}
	if len(fetch.calls) != 0 {
		t.Errorf("a browser was opened at once: %v", fetch.calls)
	}
	select {
	case <-svc.wake:
	default:
		t.Error("the request did not wake the schedule")
	}

	// The next pass crawls them one after another and clears the requests
	res, err := svc.RunOnce(ctx, nil)
	if err != nil || res.Channels != 2 {
		t.Fatalf("pass = %+v, %v", res, err)
	}
	if ids := requestedIDs(t, pool); len(ids) != 0 {
		t.Errorf("still queued: %v", ids)
	}

	// Nothing to crawl: every account is paused
	if _, err := pool.Exec(ctx, `UPDATE bot_accounts SET status = 'paused'`); err != nil {
		t.Fatal(err)
	}
	if status, msg := problem(t, errOf(svc.RequestCrawlAll(ctx))); status != 422 || msg != msgNoneToCrawl {
		t.Errorf("all paused: %d %q", status, msg)
	}
}

// requestedIDs are the channels waiting for a crawl, in id order.
func requestedIDs(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id FROM tracked_groups WHERE crawl_requested_at IS NOT NULL ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// errOf drops the count of a (count, error) pair.
func errOf(_ int, err error) error { return err }
