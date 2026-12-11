// Package crawler is the worker that reads the tracked Facebook groups and
// stores their posts as drafts for the editors to review.
//
// One pass (Service.RunOnce): for every active channel that has an active
// account and is due, open the group with that account's own browser profile,
// read the feed, and insert today's posts (Vietnam time) not stored yet; older
// posts are left out. A post is stored exactly
// as written; the poster's name, avatar and profile are never read.
//
// Accounts follow the bot account rules (internal/bot): the database only names
// the profile (secret_ref); the session lives in that profile on this machine
// and was created by a person logging in (Chrome.Login). When Facebook asks the
// account to verify itself or to log in again, the crawler marks the account
// and stops using it until an editor activates it again. It never switches
// accounts and never tries to get around a block.
package crawler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/automation"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/mediastore"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/setting"
	"dramadar-backend/internal/textmatch"
)

// Version is reported with the worker's heartbeat.
const Version = "0.1.0"

// Messages shown to editors next to a stopped account (admin UI, Vietnamese).
const (
	checkpointMessage = "Facebook asked to verify the account (checkpoint). Resolve it on the account, then activate it again."
	failedMessage     = "Could not crawl the channel (browser or connection error). See the server log for the reason."
	notGroupMessage   = "This channel's address is not a Facebook group, page or profile, so it cannot be crawled: correct the address or pause the channel."
	timedOutMessage   = "The channel took longer than the limit and was given up on. The page never finished loading: check the account's session and the server's connection."
	cancelledMessage  = "The crawl was cancelled from the admin."
	loggedOutMessage  = "The login session expired. Log in again on the crawler machine, then activate the account again."
)

// Service runs crawl passes.
type Service struct {
	pool     *pgxpool.Pool
	browser  Browser
	logger   *slog.Logger
	profiles string
	workerID string
	// now is the clock that decides which posts are from today.
	now func() time.Time
	// pause waits between two channels of a pass; tests replace it so they do
	// not sleep. It returns early when ctx is done.
	pause func(ctx context.Context, d time.Duration)
	// wake lets a crawl an editor asked for start the next pass at once.
	wake chan struct{}
	// Notify tells the editors when an account is stopped; nil sends nothing.
	Notify *notify.Service
	// Report hears the outcome of every crawl (e.g. to tell the editors); nil hears nothing.
	Report func(Report)
	// busy guards the browser windows. A crawl pass takes it for writing: it
	// must be the only thing driving a browser, both because a profile cannot
	// be opened twice and because the pace must stay that of one reader. A
	// login takes it for reading, so several people can log different accounts
	// in at once while no crawl runs; `open` then keeps one window per profile
	// and at most MaxLoginWindows of them.
	busy sync.RWMutex
	// open holds the profile directory of every login window on screen.
	open   map[string]bool
	openMu sync.Mutex
	// channelTimeout and lockWait are ChannelTimeout and LockWait; tests
	// shorten them so they do not wait out the real limits.
	channelTimeout, lockWait time.Duration
	// running cancels the crawl of a channel the admin's "Cancel all" button
	// stops. One entry per channel being read right now, removed when it finishes.
	running map[string]context.CancelFunc
	// cancelPass ends the pass itself, so "Cancel all" also cuts short the gap
	// it waits between two channels and lets go of the browser at once.
	cancelPass context.CancelFunc
	runningMu  sync.Mutex
}

// NewService creates a Service. profiles is the directory holding one browser
// profile per account, named by the account's secret_ref.
func NewService(pool *pgxpool.Pool, browser Browser, logger *slog.Logger, profiles, workerID string) *Service {
	return &Service{
		pool: pool, browser: browser, logger: logger, profiles: profiles, workerID: workerID,
		now: time.Now, pause: sleep, wake: make(chan struct{}, 1), open: map[string]bool{},
		channelTimeout: ChannelTimeout, lockWait: LockWait,
		running: map[string]context.CancelFunc{},
	}
}

// Result sums up one pass.
type Result struct {
	// Channels read successfully.
	Channels int
	// Found is the number of today's posts read; New the number stored as drafts.
	Found, New int
	// Failed counts the channels that could not be read.
	Failed int
}

// Heartbeat marks the worker as alive in the admin UI.
func (s *Service) Heartbeat(ctx context.Context) error {
	return automation.NewRecorder(s.pool).Heartbeat(ctx, s.workerID, "crawler", Version)
}

// DefaultScrolls is how many times a feed is scrolled unless told otherwise.
const DefaultScrolls = 5

// DefaultProfileDir is dir, or ~/.dramadar/crawler-profiles when dir is empty.
func DefaultProfileDir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".dramadar", "crawler-profiles"), nil
}

// ProfileDir is where the browser profile of a secret lives. The name must
// stay inside the profiles directory.
func ProfileDir(profiles, secretRef string) (string, error) {
	if secretRef == "" || strings.Contains(secretRef, "..") || filepath.IsAbs(secretRef) {
		return "", fmt.Errorf("invalid secret name %q", secretRef)
	}
	return filepath.Join(profiles, filepath.FromSlash(secretRef)), nil
}

// RunOnce crawls once every channel that is due or that an editor asked for
// (RequestCrawl). With groupID it crawls that channel only, whether it is due
// or not. It does nothing while the crawler is paused
// in the settings.
func (s *Service) RunOnce(ctx context.Context, groupID *string) (Result, error) {
	var res Result
	// A pass must be alone: no login window may be open while it drives a browser.
	// It waits for the windows to close, but not for ever — a login window lasts
	// at most LoginWait, so a lock still held well past that is one nothing will
	// release, and a pass blocked on it would never crawl again.
	if !s.lockBusy(ctx) {
		s.logger.Warn("crawl skipped: the browser is still busy", "waited", s.lockWait)
		return res, nil
	}
	defer s.busy.Unlock()
	// "Cancel all" ends the whole pass: stopping only the channels being read would leave
	// the pass waiting out its 2-5 minute gap before the next one, holding the browser all
	// the while, so a login would still be refused with "A crawl is running".
	outer := ctx
	ctx, endPass := context.WithCancel(ctx)
	defer endPass()
	s.runningMu.Lock()
	s.cancelPass = endPass
	s.runningMu.Unlock()
	defer func() {
		s.runningMu.Lock()
		s.cancelPass = nil
		s.runningMu.Unlock()
	}()
	settings, err := setting.NewService(s.pool).Get(ctx)
	if err != nil {
		return res, err
	}
	if !settings.AutomationEnabled || !settings.CrawlEnabled {
		s.logger.Info("crawl paused in the settings")
		return res, nil
	}

	q := sqlc.New(s.pool)
	targets, err := q.ListCrawlTargets(ctx, sqlc.ListCrawlTargetsParams{GroupID: groupID, OnlyDue: groupID == nil, At: s.now()})
	if err != nil {
		return res, err
	}
	/*
	 * The channels are grouped by account and each account is read by a goroutine of its own: two accounts are two
	 * people, so they read side by side, while one account reads its own channels one after another with the usual
	 * gap between them. Before 2026-12-10 the whole pass was sequential, which made a pass as slow as the sum of
	 * every channel however many accounts were available.
	 */
	byBot := map[int64][]sqlc.ListCrawlTargetsRow{}
	order := []int64{} // the accounts in the order the query gave them, so a requested channel still goes first
	for _, t := range targets {
		if t.BotStatus != sqlc.BotStatusActive {
			s.logger.Info("channel skipped: its account is not active", "group", t.ID, "bot", t.BotLabel)
			continue
		}
		if _, seen := byBot[t.BotID]; !seen {
			order = append(order, t.BotID)
		}
		byBot[t.BotID] = append(byBot[t.BotID], t)
	}

	var (
		mu      sync.Mutex
		passErr error
		wg      sync.WaitGroup
	)
	for _, botID := range order {
		wg.Add(1)
		go func(channels []sqlc.ListCrawlTargetsRow) {
			defer wg.Done()
			// One account: its channels one after another, and it stops for good once the platform stops it.
			for i, t := range channels {
				if ctx.Err() != nil {
					return
				}
				if i > 0 {
					gap := channelGap()
					s.logger.Info("waiting before the next channel", "group", t.ID, "bot", t.BotLabel, "wait", gap.Round(time.Second))
					s.pause(ctx, gap)
					if ctx.Err() != nil {
						return
					}
				}
				found, added, runErr, err := s.runWithTimeout(ctx, q, t)
				mu.Lock()
				switch {
				case err != nil:
					if passErr == nil {
						passErr = err
					}
				case runErr != nil:
					res.Failed++
				default:
					res.Channels++
					res.Found += found
					res.New += added
				}
				mu.Unlock()
				if err != nil {
					return
				}
				var stop stopError
				if errors.As(runErr, &stop) {
					// The platform stopped this account: its remaining channels are left for a later pass.
					return
				}
			}
		}(byBot[botID])
	}
	wg.Wait()
	if passErr != nil {
		return res, passErr
	}
	// A pass an editor cancelled ("Cancel all") ended as asked, so it is not an error.
	// A pass the caller cancelled (shutdown) still reports it, through the outer context.
	if outer.Err() != nil {
		return res, outer.Err()
	}
	return res, nil
}

// runWithTimeout crawls one channel under ChannelTimeout. The deadline covers
// the browser work only: a channel that hangs is given up on and recorded as
// failed, and the pass carries on with the next one. A pass cancelled from
// outside still stops altogether, because that error reaches ctx as well.
func (s *Service) runWithTimeout(ctx context.Context, q *sqlc.Queries, t sqlc.ListCrawlTargetsRow) (found, added int, runErr, err error) {
	runCtx, cancel := context.WithTimeout(ctx, s.channelTimeout)
	defer cancel()
	// Let "Cancel" reach this crawl while it runs; forget it again when it ends.
	s.runningMu.Lock()
	s.running[t.ID] = cancel
	s.runningMu.Unlock()
	defer func() {
		s.runningMu.Lock()
		delete(s.running, t.ID)
		s.runningMu.Unlock()
	}()

	found, added, runErr, err = s.run(runCtx, q, t)
	// Cancelled by an editor: the pass carries on with the next channel, as after a timeout.
	if ctx.Err() == nil && errors.Is(runCtx.Err(), context.Canceled) {
		s.logger.Info("channel cancelled by an editor", "group", t.ID, "bot", t.BotLabel)
		if runErr == nil {
			runErr = errCancelled
		}
		err = nil
	}
	// The channel ran out of time, not the pass: let the pass carry on with the next one.
	// run() has already recorded it as timed out.
	if ctx.Err() == nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		s.logger.Error("channel gave up: it took longer than the limit", "group", t.ID, "bot", t.BotLabel, "limit", s.channelTimeout, "err", runErr)
		if runErr == nil {
			runErr = errTimedOut
		}
		err = nil
	}
	return found, added, runErr, err
}

// errCancelled is the reason recorded when an editor stopped the crawl.
var errCancelled = errors.New("the crawl was cancelled")

// errTimedOut is the reason recorded when a channel hit ChannelTimeout.
var errTimedOut = errors.New("the channel took longer than the limit")

// LockWait is how long a pass waits for the open login windows before it gives
// up and leaves the crawl to the next tick. It is longer than LoginWait, so a
// window a person is still using is always waited out.
const LockWait = LoginWait + time.Minute

// lockBusy takes the browser for a pass, waiting up to LockWait. It reports
// whether it got it; the caller must unlock when it did.
func (s *Service) lockBusy(ctx context.Context) bool {
	got := make(chan struct{})
	go func() {
		s.busy.Lock()
		close(got)
	}()
	t := time.NewTimer(s.lockWait)
	defer t.Stop()
	select {
	case <-got:
		return true
	case <-ctx.Done():
	case <-t.C:
	}
	// The waiting goroutine still holds the lock once it is granted, so give it back.
	go func() {
		<-got
		s.busy.Unlock()
	}()
	return false
}

// run crawls one channel and records it as a run. runErr is why the crawl
// failed (the account is stopped when it is a stopError); err is a failure to
// record it.
func (s *Service) run(ctx context.Context, q *sqlc.Queries, t sqlc.ListCrawlTargetsRow) (found, added int, runErr, err error) {
	rec := automation.NewRecorder(s.pool)
	runID, err := rec.Start(ctx, "crawl", &t.ID, nil, &t.BotID)
	if err != nil {
		return 0, 0, nil, err
	}
	found, newIDs, runErr := s.crawl(ctx, q, t)
	added = len(newIDs)
	// Out of time: the browser was cancelled, so its own error says "context canceled".
	// Report the limit instead, or editors read a timeout as a connection problem.
	if runErr != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		runErr = errTimedOut
	}
	// Stopped by an editor: the same cancelled browser, but a person's decision, not a fault.
	if runErr != nil && errors.Is(ctx.Err(), context.Canceled) {
		runErr = errCancelled
	}
	// A crawl an editor asked for is over now, whatever its outcome.
	if err := q.ClearCrawlRequest(context.WithoutCancel(ctx), t.ID); err != nil {
		return 0, 0, runErr, err
	}
	// "Last crawled" is when the crawl ended, not when its feed had been read: it used to be
	// written inside crawl(), which left the channel's column minutes ahead of the crawl log's
	// own row for the same crawl (noticed 2026-12-11).
	//
	// A failed crawl moves it too, deliberately: the schedule reads this column to decide what
	// is due, and a pass runs every ScheduleEvery (a minute). Leaving it behind on failure would
	// retry a broken channel every minute for the rest of its two-hour slot, which is exactly
	// how a channel whose browser hangs would crowd out the others.
	if err := q.MarkChannelCrawled(context.WithoutCancel(ctx), t.ID); err != nil {
		return 0, 0, runErr, err
	}
	status, message := "succeeded", (*string)(nil)
	if runErr != nil {
		status = "failed"
		// Shown to editors: the platform's stop reason, or a general note (the details are in the log).
		text := failedMessage
		switch {
		case errors.Is(runErr, errNotGroup):
			text = notGroupMessage
		// A timeout is not a browser error: say which limit was hit, so the log is not the only place that knows
		case errors.Is(runErr, errTimedOut):
			text = timedOutMessage
		// An editor stopped it: its own status, so the crawl log keeps people apart from faults
		case errors.Is(runErr, errCancelled):
			status, text = "cancelled", cancelledMessage
		}
		message = &text
		var stop stopError
		if errors.As(runErr, &stop) {
			text = stop.message
			if err := q.StopBot(ctx, sqlc.StopBotParams{ID: t.BotID, Status: stop.status, Message: &stop.message}); err != nil {
				return 0, 0, runErr, err
			}
			s.Notify.Once(context.WithoutCancel(ctx), fmt.Sprintf("bot-stopped:%d:%d", t.BotID, runID), fmt.Sprintf("Bot “%s” stopped while crawling “%s”: %s", t.BotLabel, t.Name, stop.message), "/admin/bots")
		}
		s.logger.Error("crawl failed", "group", t.ID, "bot", t.BotLabel, "err", runErr)
	} else {
		s.logger.Info("crawled", "group", t.ID, "bot", t.BotLabel, "found", found, "new", added)
	}
	// The run is finished even when the pass was cancelled meanwhile.
	err = rec.Finish(context.WithoutCancel(ctx), runID, status, found, added, message)
	if s.Report != nil {
		r := Report{RunID: runID, Channel: t.Name, Bot: t.BotLabel, NewIDs: newIDs}
		if message != nil {
			var stop stopError
			r.Failure, r.Stopped = *message, errors.As(runErr, &stop)
		}
		s.Report(r)
	}
	return found, added, runErr, err
}

// Report is the outcome of one crawl, as told to Service.Report.
type Report struct {
	RunID   int64
	Channel string
	Bot     string
	// NewIDs are the posts the crawl stored as new drafts.
	NewIDs []string
	// Failure is why the crawl failed, as shown to editors; "" when it succeeded.
	Failure string
	// Stopped is set when the failure stopped the account (told separately).
	Stopped bool
}

// stopError: the platform stopped the account; the crawler stops using it.
type stopError struct {
	status  sqlc.BotStatus
	message string
}

func (e stopError) Error() string { return e.message }

// errNotGroup: the channel's address is not a Facebook group, page or profile.
var errNotGroup = errors.New("not a Facebook group, page or profile")

func (s *Service) crawl(ctx context.Context, q *sqlc.Queries, t sqlc.ListCrawlTargetsRow) (found int, newIDs []string, err error) {
	// The logged-in browser only ever opens a group, a page or a profile, whatever an editor typed
	if !IsSourceURL(t.Url) {
		return 0, nil, fmt.Errorf("channel address %q: %w", t.Url, errNotGroup)
	}
	dir, err := ProfileDir(s.profiles, t.SecretRef)
	if err != nil {
		return 0, nil, err
	}
	page, err := s.browser.Fetch(ctx, dir, feedURL(t.Url))
	if err != nil {
		return 0, nil, err
	}
	switch page.State {
	case PageCheckpoint:
		return 0, nil, stopError{status: sqlc.BotStatusCheckpoint, message: checkpointMessage}
	case PageLoggedOut:
		return 0, nil, stopError{status: sqlc.BotStatusError, message: loggedOutMessage}
	}

	// The channel's avatar, when the page showed one: only an address on the platform's media servers
	if mediastore.IsSourceURL(page.Logo) {
		if err := q.SetChannelLogo(ctx, sqlc.SetChannelLogoParams{ID: t.ID, Logo: &page.Logo}); err != nil {
			return 0, nil, err
		}
	}

	items := postedSince(Extract(page.Payloads), since(t.LastCrawledAt, s.now()))
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		qtx := q.WithTx(tx)
		for _, it := range items {
			ok, err := store(ctx, qtx, t, it)
			if err != nil {
				return fmt.Errorf("post %s: %w", it.ExternalID, err)
			}
			if ok {
				newIDs = append(newIDs, "fb-"+it.ExternalID)
			}
		}
		return qtx.MarkBotUsed(ctx, t.BotID)
	})
	if err != nil {
		return 0, nil, err
	}
	return len(items), newIDs, nil
}

// Source kinds: what a channel's address points at.
const (
	sourceNone     = ""
	sourceGroup    = "group"
	sourceTimeline = "timeline" // a page's or a person's own posts
)

// reservedPaths are first path segments of facebook.com that are parts of the
// site, not a page or a profile; the logged-in browser never opens them.
var reservedPaths = map[string]bool{
	"login": true, "logout": true, "checkpoint": true, "recover": true, "settings": true, "messages": true,
	"marketplace": true, "watch": true, "gaming": true, "events": true, "friends": true, "notifications": true,
	"bookmarks": true, "pages": true, "groups": true, "people": true, "stories": true, "reels": true,
	"photo": true, "photos": true, "videos": true, "share": true, "sharer": true, "dialog": true,
	"plugins": true, "policies": true, "privacy": true, "help": true, "business": true, "adsmanager": true,
	"profile": true, "search": true, "hashtag": true, "saved": true, "memories": true, "fundraisers": true,
	"composer": true, "payments": true, "security": true, "legal": true, "terms": true, "permalink": true,
}

var (
	slugPattern   = regexp.MustCompile(`^[A-Za-z0-9.]{5,}$`)
	digitsPattern = regexp.MustCompile(`^[0-9]+$`)
)

// sourceKind tells what the https address raw is on Facebook: a group, the
// timeline of a page or a person, or nothing the crawler opens. These are the
// only addresses opened with an account's session, whatever an editor typed:
//
//	/groups/<id or name>            a group
//	/<name>                         a page or a person (their user name)
//	/profile.php?id=<number>        a person or a page without a user name
//	/people/<name>/<number>, /p/<name-number>
func sourceKind(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return sourceNone
	}
	host := strings.ToLower(u.Hostname())
	if host != "facebook.com" && host != "www.facebook.com" && host != "m.facebook.com" && host != "web.facebook.com" {
		return sourceNone
	}
	if strings.HasPrefix(u.Path, "/groups/") && len(u.Path) > len("/groups/") {
		return sourceGroup
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	query := u.Query()
	switch {
	case len(parts) == 1 && parts[0] == "profile.php":
		if len(query) == 1 && digitsPattern.MatchString(query.Get("id")) {
			return sourceTimeline
		}
	case u.RawQuery != "":
		// A page or profile address carries no query: anything else is some other screen.
	case len(parts) == 1 && slugPattern.MatchString(parts[0]) && !reservedPaths[strings.ToLower(parts[0])] && !strings.HasSuffix(strings.ToLower(parts[0]), ".php"):
		return sourceTimeline
	case len(parts) == 3 && parts[0] == "people" && digitsPattern.MatchString(parts[2]):
		return sourceTimeline
	case len(parts) == 2 && parts[0] == "p" && parts[1] != "":
		return sourceTimeline
	}
	return sourceNone
}

// IsSourceURL reports whether raw is an address the crawler reads: a Facebook
// group, page or profile (see sourceKind).
func IsSourceURL(raw string) bool { return sourceKind(raw) != sourceNone }

// Window is how far back every crawl reads, the first one of a channel
// included. With the default interval of two hours it leaves an hour of
// overlap, so a post written between two crawls is not missed, and a post
// whose time the feed rounds down is still caught.
// Until 2026-12-10 the rule was "the same calendar day", which dropped a post
// written at 23:59 as soon as the next crawl ran after midnight; it then read
// from the previous crawl, which let a missed pass leave a gap.
const Window = 3 * time.Hour

// since is the moment a crawl reads from: always Window back, whether or not
// the channel was crawled before. A channel left alone for days therefore
// brings in the last three hours, not its whole feed.
func since(_ *time.Time, now time.Time) time.Time {
	return now.Add(-Window)
}

// postedSince keeps the posts written after a moment. Older posts in the feed
// are not stored: a crawl only brings in what is new to it.
func postedSince(items []Item, from time.Time) []Item {
	recent := items[:0:0]
	for _, it := range items {
		if it.PostedAt.After(from) {
			recent = append(recent, it)
		}
	}
	return recent
}

// store inserts one post as a draft; false when it was already stored.
func store(ctx context.Context, q *sqlc.Queries, t sqlc.ListCrawlTargetsRow, it Item) (bool, error) {
	id := "fb-" + it.ExternalID
	summary := Title(it.Text)
	hash := sha256.Sum256([]byte(it.Text))
	searchText := post.SearchText(post.Post{Summary: summary, Source: post.Source{Group: t.Name}})
	n, err := q.InsertCrawledPost(ctx, sqlc.InsertCrawledPostParams{
		ID: id, GroupID: t.ID, ExternalID: it.ExternalID, Url: postURL(t.Url, it.ExternalID),
		PostedAt: it.PostedAt, Summary: summary, Content: it.Text, ContentHash: hex.EncodeToString(hash[:]),
		SearchFolded: textmatch.Fold(searchText), Author: it.Author,
	})
	if err != nil {
		return false, err
	}
	if n == 0 { // already stored: only a missing author is added
		if it.Author == "" {
			return false, nil
		}
		return false, q.FillCrawledAuthor(ctx, sqlc.FillCrawledAuthorParams{ID: id, Author: it.Author})
	}
	// Photos first, then videos, as addresses of the platform; the media store copies the files later.
	// Only addresses on the platform's media servers are kept: a page cannot make the site load another host.
	it.Images = slices.DeleteFunc(it.Images, func(img Image) bool { return !mediastore.IsSourceURL(img.URL) })
	it.Videos = slices.DeleteFunc(it.Videos, func(v Video) bool { return !mediastore.IsSourceURL(v.URL) })
	for i, img := range it.Images {
		if err := q.InsertCrawledMedia(ctx, sqlc.InsertCrawledMediaParams{
			PostID: id, ID: fmt.Sprintf("img%d", i+1), Position: int32(i), Type: "image", Src: img.URL,
			Width: int32(img.Width), Height: int32(img.Height),
		}); err != nil {
			return false, err
		}
	}
	for i, vid := range it.Videos {
		var poster *string
		if vid.Poster != "" && mediastore.IsSourceURL(vid.Poster) {
			poster = &vid.Poster
		}
		if err := q.InsertCrawledMedia(ctx, sqlc.InsertCrawledMediaParams{
			PostID: id, ID: fmt.Sprintf("vid%d", i+1), Position: int32(len(it.Images) + i), Type: "video", Src: vid.URL,
			Poster: poster, Width: int32(vid.Width), Height: int32(vid.Height),
		}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// feedURL is the address opened to read a channel: a group's feed with the
// newest posts first; a page's or a person's timeline as it is.
func feedURL(channelURL string) string {
	if sourceKind(channelURL) != sourceGroup {
		return channelURL
	}
	sep := "?"
	if strings.Contains(channelURL, "?") {
		sep = "&"
	}
	return channelURL + sep + "sorting_setting=CHRONOLOGICAL"
}

// postURL is the address of a post of a channel: under the group, or under the
// page's or person's user name or number.
func postURL(channelURL, externalID string) string {
	base, _, _ := strings.Cut(channelURL, "?")
	base = strings.TrimRight(base, "/")
	if sourceKind(channelURL) != sourceTimeline {
		return base + "/posts/" + externalID + "/"
	}
	u, err := url.Parse(channelURL)
	if err != nil {
		return base + "/posts/" + externalID + "/"
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	owner := parts[0]
	switch {
	case parts[0] == "profile.php":
		owner = u.Query().Get("id")
	case parts[0] == "people":
		owner = parts[2]
	case parts[0] == "p":
		// "/p/Some-Name-1000123": the number after the last dash is the owner.
		owner = parts[1][strings.LastIndex(parts[1], "-")+1:]
	}
	return "https://www.facebook.com/" + owner + "/posts/" + externalID + "/"
}

// TitleLength is the most characters of a crawled post's first line kept as its title.
const TitleLength = 120

// Title is the provisional title of a crawled post: its first line, cut at a
// word. Editors rewrite it on the review screen (AI titles are not built yet).
func Title(text string) string {
	line := ""
	for l := range strings.SplitSeq(text, "\n") {
		if line = strings.Join(strings.Fields(l), " "); line != "" {
			break
		}
	}
	if utf8.RuneCountInString(line) <= TitleLength {
		return line
	}
	cut := string([]rune(line)[:TitleLength])
	if i := strings.LastIndex(cut, " "); i > TitleLength/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:-") + "…"
}
