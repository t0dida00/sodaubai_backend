package postrequest

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/httpx"
)

// fakeReader stands in for the crawler: it records the links it was asked to
// read and answers what the test set.
type fakeReader struct {
	read    chan string
	postID  string
	created bool
	err     error
	// bot is the account the worker was told to read a Facebook link with.
	bot int64
}

func (f *fakeReader) ReadThreadsPost(_ context.Context, url string) (string, bool, error) {
	f.read <- url
	return f.postID, f.created, f.err
}

// ReadFacebookPost records the account it was told to read with, so a test can
// check the editor's choice reached the worker.
func (f *fakeReader) ReadFacebookPost(_ context.Context, url string, botID int64) (string, bool, error) {
	f.bot = botID
	f.read <- url
	return f.postID, f.created, f.err
}

// onlyThreads stands in for the crawler's own judgement of an address: it
// reads Threads links and refuses everything else, as the crawler does today.
type onlyThreads struct{}

func (onlyThreads) CheckReadable(_ context.Context, url string) error {
	if strings.Contains(url, "threads.com") {
		return nil
	}
	return httpx.Invalid("This link is on a site the crawler cannot read")
}

func (onlyThreads) NeedsBot(string) bool { return false }

// bothPlatforms reads Threads and Facebook, as the crawler does: a Facebook
// link needs the account the editor chose.
type bothPlatforms struct{}

func (bothPlatforms) CheckReadable(context.Context, string) error { return nil }

func (bothPlatforms) NeedsBot(url string) bool { return strings.Contains(url, "facebook.com") }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// request stores one open suggestion and returns its id.
func request(t *testing.T, pool *pgxpool.Pool, url string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO post_requests (url) VALUES ($1) RETURNING id`, url).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// draft stores a post the check can point at: post_requests.post_id has a
// foreign key, so a check may only record a draft that exists.
func draft(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`INSERT INTO tracked_groups (id, name, url) VALUES ('threads', 'Threads', '')
		 ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO posts (id, group_id, external_id, url, posted_at, summary, content, content_hash,
		                    verify_status, ai_summary, search_folded)
		 VALUES ($1, 'threads', $1, 'https://www.threads.com/@a/post/'||$1, now(), 'T', 'C', 'h',
		         'unverified', '', 't')`, id); err != nil {
		t.Fatal(err)
	}
}

func checkState(t *testing.T, pool *pgxpool.Pool, id int64) (state string, postID, checkErr *string) {
	t.Helper()
	var requested, started, checked *time.Time
	if err := pool.QueryRow(context.Background(),
		`SELECT check_requested_at, check_started_at, checked_at, post_id, check_error
		 FROM post_requests WHERE id = $1`, id).Scan(&requested, &started, &checked, &postID, &checkErr); err != nil {
		t.Fatal(err)
	}
	switch {
	case started != nil:
		return "running", postID, checkErr
	case requested != nil:
		return "queued", postID, checkErr
	case checked != nil:
		return "checked", postID, checkErr
	}
	return "", postID, checkErr
}

// Pressing "Check" must answer at once: the read itself takes about half a
// minute, far too long to hold the editor's request open for.
func TestRequestCheckQueuesInsteadOfReading(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	id := request(t, pool, "https://www.threads.com/@a/post/ABC12345")

	if err := svc.RequestCheck(ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := checkState(t, pool, id); state != "queued" {
		t.Errorf("state = %q, want it waiting for the worker", state)
	}
}

// Pressing twice must not queue the read twice.
func TestRequestCheckIgnoresASecondPress(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	id := request(t, pool, "https://www.threads.com/@a/post/ABC12345")

	for range 3 {
		if err := svc.RequestCheck(ctx, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	var waiting int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM post_requests WHERE check_requested_at IS NOT NULL`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if waiting != 1 {
		t.Errorf("%d checks waiting, want one", waiting)
	}
}

func TestRequestCheckRefusesAnUnknownRequest(t *testing.T) {
	_, svc, _, _ := setup(t)
	err := svc.RequestCheck(context.Background(), 9999, 0)
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Status != 404 {
		t.Errorf("error = %v, want a 404", err)
	}
}

// The worker reads the queued link and records the draft it made.
func TestCheckLoopReadsAQueuedLink(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := request(t, pool, "https://www.threads.com/@a/post/ABC12345")
	draft(t, pool, "th-ABC12345")
	reader := &fakeReader{read: make(chan string, 4), postID: "th-ABC12345", created: true}

	go CheckLoop(ctx, svc, reader, 50*time.Millisecond, quiet())
	if err := svc.RequestCheck(ctx, id, 0); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-reader.read:
		if got != "https://www.threads.com/@a/post/ABC12345" {
			t.Errorf("read %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never read the queued link")
	}

	// It records the draft, and the check leaves the queue.
	waitFor(t, func() bool {
		state, postID, _ := checkState(t, pool, id)
		return state == "checked" && postID != nil && *postID == "th-ABC12345"
	}, "the draft was never recorded")
}

// A read that fails keeps its reason, so the editor is told what went wrong.
func TestCheckLoopKeepsTheReason(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := request(t, pool, "https://www.threads.com/@a/post/ABC12345")
	reader := &fakeReader{read: make(chan string, 4), err: httpx.Invalid("The post could not be read")}

	go CheckLoop(ctx, svc, reader, 50*time.Millisecond, quiet())
	if err := svc.RequestCheck(ctx, id, 0); err != nil {
		t.Fatal(err)
	}

	waitFor(t, func() bool {
		state, postID, checkErr := checkState(t, pool, id)
		return state == "checked" && postID == nil && checkErr != nil && *checkErr == "The post could not be read"
	}, "the reason was never recorded")
}

// A worker that stopped mid-read must not strand the check: the next start
// puts it back in the queue.
func TestCheckLoopPutsBackChecksLeftByARestart(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := request(t, pool, "https://www.threads.com/@a/post/ABC12345")
	draft(t, pool, "th-ABC12345")
	// As a worker killed mid-read would have left it.
	if _, err := pool.Exec(ctx,
		`UPDATE post_requests SET check_started_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	reader := &fakeReader{read: make(chan string, 4), postID: "th-ABC12345", created: true}

	go CheckLoop(ctx, svc, reader, 50*time.Millisecond, quiet())
	select {
	case <-reader.read:
	case <-time.After(5 * time.Second):
		t.Fatal("the stranded check was never read again")
	}
}

func waitFor(t *testing.T, ok func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(msg)
}

// "Check all" queues every open request that has not been read, and the count
// it returns is what the button showed.
func TestRequestChecksQueuesEveryOpenRequest(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	a := request(t, pool, "https://www.threads.com/@a/post/AAA11111")
	b := request(t, pool, "https://www.threads.com/@a/post/BBB22222")

	n, err := svc.RequestChecks(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("queued = %d, want both requests", n)
	}
	for _, id := range []int64{a, b} {
		if state, _, _ := checkState(t, pool, id); state != "queued" {
			t.Errorf("request %d: state = %q, want it waiting for the worker", id, state)
		}
	}
}

// A request already queued, being read, or read once is left alone, so a
// second "Check all" does not read the same link again.
func TestRequestChecksSkipsWhatIsAlreadyDone(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	queued := request(t, pool, "https://www.threads.com/@a/post/AAA11111")
	if err := svc.RequestCheck(ctx, queued, 0); err != nil {
		t.Fatal(err)
	}
	done := request(t, pool, "https://www.threads.com/@a/post/BBB22222")
	draft(t, pool, "th-done")
	if _, err := pool.Exec(ctx,
		`UPDATE post_requests SET checked_at = now(), post_id = 'th-done' WHERE id = $1`, done); err != nil {
		t.Fatal(err)
	}
	fresh := request(t, pool, "https://www.threads.com/@a/post/CCC33333")

	n, err := svc.RequestChecks(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("queued = %d, want only the request nobody has read", n)
	}
	if state, _, _ := checkState(t, pool, fresh); state != "queued" {
		t.Errorf("fresh request: state = %q, want it waiting", state)
	}
	if state, _, _ := checkState(t, pool, done); state != "checked" {
		t.Errorf("read request: state = %q, want it left as it was", state)
	}
}

// A handled request is not read: "Check all" works through the Open tab only.
func TestRequestChecksLeavesHandledRequests(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	id := request(t, pool, "https://www.threads.com/@a/post/AAA11111")
	if _, err := pool.Exec(ctx, `UPDATE post_requests SET status = 'dismissed' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	n, err := svc.RequestChecks(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("queued = %d, want nothing: the request is not open", n)
	}
}

// The list carries the number "Check all" would read, so the button's count
// matches what pressing it does.
func TestListCountsWhatCheckAllWouldRead(t *testing.T) {
	pool, svc, _, _ := setup(t)
	ctx := context.Background()
	request(t, pool, "https://www.threads.com/@a/post/AAA11111")
	request(t, pool, "https://www.threads.com/@a/post/BBB22222")

	list, err := svc.List(ctx, "open", 1)
	if err != nil {
		t.Fatal(err)
	}
	if list.Checkable != 2 {
		t.Errorf("checkable = %d, want both open requests", list.Checkable)
	}

	if _, err := svc.RequestChecks(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if list, err = svc.List(ctx, "open", 1); err != nil {
		t.Fatal(err)
	}
	if list.Checkable != 0 {
		t.Errorf("checkable = %d, want nothing left once they are queued", list.Checkable)
	}
}

// A link nothing can read must be refused while the editor is still waiting,
// not queued and failed a minute later by the worker.
func TestRequestCheckRefusesALinkNothingCanRead(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(onlyThreads{})
	ctx := context.Background()
	id := request(t, pool, "https://example.com/some/post")

	err := svc.RequestCheck(ctx, id, 0)
	if err == nil {
		t.Fatal("want the press refused, got nil")
	}
	if state, _, _ := checkState(t, pool, id); state != "" {
		t.Errorf("state = %q, want the request left out of the queue", state)
	}
}

// "Check all" queues only what can be read, and its count says the same, so
// the button never promises more reads than it starts.
func TestRequestChecksSkipsLinksNothingCanRead(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(onlyThreads{})
	ctx := context.Background()
	fb := request(t, pool, "https://example.com/some/post")
	th := request(t, pool, "https://www.threads.com/@a/post/AAA11111")

	list, err := svc.List(ctx, "open", 1)
	if err != nil {
		t.Fatal(err)
	}
	if list.Checkable != 1 {
		t.Errorf("checkable = %d, want only the link something can read", list.Checkable)
	}

	n, err := svc.RequestChecks(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("queued = %d, want only the link something can read", n)
	}
	if state, _, _ := checkState(t, pool, th); state != "queued" {
		t.Errorf("threads link: state = %q, want it waiting", state)
	}
	if state, _, _ := checkState(t, pool, fb); state != "" {
		t.Errorf("unreadable link: state = %q, want it left out of the queue", state)
	}
}

// bot stores a crawler account and returns its id.
func bot(t *testing.T, pool *pgxpool.Pool, label string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO bot_accounts (label, secret_ref, status) VALUES ($1, $1, 'active') RETURNING id`,
		label).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A Facebook post is visible to some accounts and not others, so checking one
// without naming an account must be refused rather than guessed at.
func TestRequestCheckWantsAnAccountForAFacebookLink(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(bothPlatforms{})
	ctx := context.Background()
	id := request(t, pool, "https://www.facebook.com/groups/a/posts/1234567890")

	if err := svc.RequestCheck(ctx, id, 0); err == nil {
		t.Fatal("want the press refused without an account, got nil")
	}
	if state, _, _ := checkState(t, pool, id); state != "" {
		t.Errorf("state = %q, want the request left out of the queue", state)
	}
}

// A Threads post reads the same for any active account, so none is asked for.
func TestRequestCheckNeedsNoAccountForAThreadsLink(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(bothPlatforms{})
	ctx := context.Background()
	id := request(t, pool, "https://www.threads.com/@a/post/AAA11111")

	if err := svc.RequestCheck(ctx, id, 0); err != nil {
		t.Fatalf("RequestCheck: %v", err)
	}
	if state, _, _ := checkState(t, pool, id); state != "queued" {
		t.Errorf("state = %q, want it waiting for the worker", state)
	}
}

// The account the editor chose must reach the worker, which reads the link
// minutes later: nothing else remembers the choice by then.
func TestTheChosenAccountReachesTheWorker(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(bothPlatforms{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	chosen := bot(t, pool, "FB Bot 2")
	id := request(t, pool, "https://www.facebook.com/groups/a/posts/1234567890")
	draft(t, pool, "fb-1234567890")

	reader := &fakeReader{read: make(chan string, 1), postID: "fb-1234567890", created: true}
	go CheckLoop(ctx, svc, reader, CheckEvery, quiet())

	if err := svc.RequestCheck(ctx, id, chosen); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reader.read:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never read the link")
	}
	if reader.bot != chosen {
		t.Errorf("read with account %d, want the one the editor chose (%d)", reader.bot, chosen)
	}
}

// "Check all" reads every link with the one account it was given, so a run
// does not stop at the first Facebook link for want of a choice.
func TestCheckAllUsesTheAccountItWasGiven(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(bothPlatforms{})
	ctx := context.Background()
	chosen := bot(t, pool, "FB Bot 1")
	fb := request(t, pool, "https://www.facebook.com/groups/a/posts/1234567890")

	n, err := svc.RequestChecks(ctx, chosen)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("queued = %d, want the Facebook link queued", n)
	}
	var got *int64
	if err := pool.QueryRow(ctx, `SELECT check_bot_id FROM post_requests WHERE id = $1`, fb).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != chosen {
		t.Errorf("check_bot_id = %v, want the account Check all was given (%d)", got, chosen)
	}
}

// A read that failed left no draft, so the request must be offered again: an
// editor fixes the address or picks another account and presses once more.
// Treating a failure as "read" hid "Check all" with nothing actually read.
func TestAFailedReadIsOfferedAgain(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(bothPlatforms{})
	ctx := context.Background()
	id := request(t, pool, "https://www.facebook.com/groups/a/posts/1234567890")
	if _, err := pool.Exec(ctx,
		`UPDATE post_requests SET checked_at = now(), check_error = 'the page did not load' WHERE id = $1`,
		id); err != nil {
		t.Fatal(err)
	}

	list, err := svc.List(ctx, "open", 1)
	if err != nil {
		t.Fatal(err)
	}
	if list.Checkable != 1 {
		t.Errorf("checkable = %d, want the failed read offered again", list.Checkable)
	}

	n, err := svc.RequestChecks(ctx, bot(t, pool, "FB Bot 1"))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("queued = %d, want the failed read queued again", n)
	}
}

// A read that made a draft is done with: reading it again would make a second
// draft of the same post.
func TestAReadThatMadeADraftIsNotOfferedAgain(t *testing.T) {
	pool, svc, _, _ := setup(t)
	svc.UseReader(bothPlatforms{})
	ctx := context.Background()
	id := request(t, pool, "https://www.threads.com/@a/post/AAA11111")
	draft(t, pool, "th-AAA11111")
	if _, err := pool.Exec(ctx,
		`UPDATE post_requests SET checked_at = now(), post_id = 'th-AAA11111' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}

	list, err := svc.List(ctx, "open", 1)
	if err != nil {
		t.Fatal(err)
	}
	if list.Checkable != 0 {
		t.Errorf("checkable = %d, want nothing: the read made a draft", list.Checkable)
	}
}
