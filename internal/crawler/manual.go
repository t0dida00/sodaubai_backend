package crawler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/setting"
)

// LoginWait is how long the login window waits for the person.
const LoginWait = 5 * time.Minute

// MaxLoginWindows is how many login windows may stand open at once. Several
// accounts can be logged in side by side; the cap is there because each headed
// Chrome costs a few hundred megabytes of the crawler machine's memory and they
// all share the one screen.
const MaxLoginWindows = 10

// Messages of the admin's "crawl now" and "log in" buttons (shown to editors).
const (
	msgDisabled        = "This server does not run the crawler. Set CRAWLER_ENABLED on a machine with Chrome and try again."
	msgBusy            = "A crawl is running, try again in a few minutes"
	msgLoginOpen       = "This account already has a login window open on the crawler machine"
	msgTooManyLogin    = "Too many login windows are open. Finish one of them first."
	msgPaused          = "The crawler is turned off in Settings"
	msgNoTarget        = "This channel cannot be crawled: it is paused or has no bot assigned"
	msgBotInactive     = "The bot account \"%s\" is not active"
	msgBotNotFound     = "Account not found"
	msgNoneToCrawl     = "No tracked channel has an active bot account"
	msgLoginAborted    = "Login not finished: the window was closed or the wait ran out"
	msgLoginFailed     = "Could not open the browser on the crawler machine. See the server log for the reason."
	msgCheckOK         = "The account is still logged in."
	msgCheckLoggedOut  = "The login session is gone: the account must be logged in again."
	msgCheckCheckpoint = "Facebook is asking this account to verify itself (checkpoint). Resolve it on the account, then log in again."
	msgCheckFailed     = "Could not open Facebook to check the account. See the server log for the reason."
)

// RequestCrawl queues a channel for the crawler's next pass, whether it is
// due or not, for the admin's "crawl now" button. It answers at once: the
// crawl itself runs in Loop, and the channel shows as requested until it is
// over. Errors carry a message for the editor.
func (s *Service) RequestCrawl(ctx context.Context, groupID string) error {
	settings, err := setting.NewService(s.pool).Get(ctx)
	if err != nil {
		return err
	}
	if !settings.AutomationEnabled || !settings.CrawlEnabled {
		return httpx.Conflict(msgPaused)
	}
	q := sqlc.New(s.pool)
	targets, err := q.ListCrawlTargets(ctx, sqlc.ListCrawlTargetsParams{GroupID: &groupID, At: s.now()})
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return httpx.Invalid(msgNoTarget)
	}
	if t := targets[0]; t.BotStatus != sqlc.BotStatusActive {
		return httpx.Invalid(msgBotInactive, t.BotLabel)
	}
	if err := q.RequestCrawl(ctx, groupID); err != nil {
		return err
	}
	select {
	case s.wake <- struct{}{}:
	default: // a pass is already about to start
	}
	return nil
}

// CancelAll stops every crawl at once, for the admin's "Cancel all" button,
// and returns how many channels it stopped.
//
// It empties the queue and stops every crawl under way, so a pass that is
// stuck on a channel frees the whole list within seconds instead of running
// each one to ChannelTimeout. The pass itself ends after its current channels
// report; the next scheduled pass starts normally.
func (s *Service) CancelAll(ctx context.Context) (int, error) {
	q := sqlc.New(s.pool)
	queued, err := q.CancelAllCrawlRequests(ctx)
	if err != nil {
		return 0, err
	}
	stopped := map[string]bool{}
	for _, id := range queued {
		stopped[id] = true
	}

	// Copy the cancels out before calling them: each one removes its own entry.
	s.runningMu.Lock()
	running := make(map[string]context.CancelFunc, len(s.running))
	for id, cancel := range s.running {
		running[id] = cancel
	}
	endPass := s.cancelPass
	s.runningMu.Unlock()
	for id, cancel := range running {
		cancel()
		stopped[id] = true
	}
	// End the pass too, or it waits out its gap before the next channel while still holding
	// the browser, and a login would go on being refused for minutes after the button was pressed.
	if endPass != nil {
		endPass()
	}

	s.logger.InfoContext(ctx, "all crawls cancelled", "queued", len(queued), "running", len(running), "pass", endPass != nil)
	return len(stopped), nil
}

// RequestCrawlAll queues every tracked channel whose account is active, for
// the admin's "Crawl all" button, and returns how many were queued. The
// channels are then crawled one after another by the next pass, as a
// scheduled pass does. Errors carry a message for the editor.
func (s *Service) RequestCrawlAll(ctx context.Context) (int, error) {
	settings, err := setting.NewService(s.pool).Get(ctx)
	if err != nil {
		return 0, err
	}
	if !settings.AutomationEnabled || !settings.CrawlEnabled {
		return 0, httpx.Conflict(msgPaused)
	}
	q := sqlc.New(s.pool)
	targets, err := q.ListCrawlTargets(ctx, sqlc.ListCrawlTargetsParams{At: s.now()})
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, t := range targets {
		if t.BotStatus != sqlc.BotStatusActive {
			continue
		}
		if err := q.RequestCrawl(ctx, t.ID); err != nil {
			return queued, err
		}
		queued++
	}
	if queued == 0 {
		return 0, httpx.Invalid(msgNoneToCrawl)
	}
	select {
	case s.wake <- struct{}{}:
	default: // a pass is already about to start
	}
	return queued, nil
}

// CheckWait is how long a check of one account may take. Opening the platform
// and reading the page takes about half a minute, well past the HTTP server's
// WriteTimeout, so the route extends its own deadline to this.
const CheckWait = 2 * time.Minute

// CheckResult is what a check of one account found.
type CheckResult struct {
	// LoggedIn is true only when every platform checked showed the account its
	// own page.
	LoggedIn bool `json:"loggedIn"`
	// Status is the account's status after the check: unchanged while it is
	// logged in, "error" or "checkpoint" when a platform refused it.
	Status string `json:"status"`
	// Message says what was found, for the editor.
	Message string `json:"message"`
	// Platforms is what each platform answered, in the order checked.
	Platforms []PlatformCheck `json:"platforms"`
}

// PlatformCheck is what one platform answered during a check.
type PlatformCheck struct {
	// Platform is the site checked ("facebook", "threads").
	Platform string `json:"platform"`
	// LoggedIn is true when it showed the account its own page.
	LoggedIn bool `json:"loggedIn"`
	// Message says what that platform answered, for the editor.
	Message string `json:"message"`
}

// checkedPlatforms are the sites a check opens, in order. A profile holds a
// separate session per site although both are Meta's, so an account can open
// one and not the other: that is exactly what the check is for. A crawl uses
// Facebook and "Check" on a post request uses either, so both are worth
// knowing about before the next run fails.
var checkedPlatforms = []struct {
	name string
	url  string
}{
	{"facebook", "https://www.facebook.com/"},
	{"threads", "https://www.threads.com/"},
}

// CheckBot opens Facebook with the account's stored session and reports
// whether it is still logged in, for the admin's "Check login" button.
//
// It answers a question an editor otherwise has to wait for a crawl to learn:
// a session can expire or hit a checkpoint at any time, and until something
// crawls, the account still looks usable. Nothing is crawled and no post is
// stored; the page is opened and thrown away.
//
// A refused account is stopped here as a crawl would stop it, so the admin and
// the next pass agree about it. An account that answers is left as it is: this
// button reports, it does not activate (an account the platform stopped is
// reactivated by a person, who confirms they have checked it).
func (s *Service) CheckBot(ctx context.Context, botID int64) (CheckResult, error) {
	// The read side, like a login: several checks may run at once, a crawl pass may not.
	if !s.busy.TryRLock() {
		return CheckResult{}, httpx.Conflict(msgBusy)
	}
	defer s.busy.RUnlock()

	q := sqlc.New(s.pool)
	bot, err := q.GetBot(ctx, botID)
	if errors.Is(err, pgx.ErrNoRows) {
		return CheckResult{}, httpx.NotFound(msgBotNotFound)
	}
	if err != nil {
		return CheckResult{}, err
	}
	dir, err := ProfileDir(s.profiles, bot.SecretRef)
	if err != nil {
		return CheckResult{}, httpx.Invalid("Invalid secret name")
	}
	// One browser per profile: a window open for a login is using this one.
	if err := s.claimWindow(dir); err != nil {
		return CheckResult{}, err
	}
	defer s.releaseWindow(dir)

	// A check must end by itself: the browser can hang exactly as it does during a crawl,
	// and nothing else would stop it (a crawl has ChannelTimeout, this has no pass behind it).
	ctx, cancel := context.WithTimeout(ctx, CheckWait)
	defer cancel()

	// Each platform's own home page: logged in it shows the feed, logged out the login form.
	// Both are read with the one profile, in one browser run after another, because the crawler
	// reads Facebook while "Check" on a post request reads Threads: either may be the refused one.
	var checked []PlatformCheck
	for _, p := range checkedPlatforms {
		page, err := s.browser.Fetch(ctx, dir, p.url)
		if err != nil {
			s.logger.ErrorContext(ctx, "check failed", "bot", bot.Label, "platform", p.name, "err", err)
			return CheckResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgCheckFailed}
		}
		switch page.State {
		case PageCheckpoint:
			// A refused account is stopped whichever platform refused it: the session is one.
			return s.stopChecked(ctx, q, bot.ID, bot.Label, p.name, append(checked, PlatformCheck{
				Platform: p.name, Message: msgCheckCheckpoint,
			}), sqlc.BotStatusCheckpoint, msgCheckCheckpoint)
		case PageLoggedOut:
			return s.stopChecked(ctx, q, bot.ID, bot.Label, p.name, append(checked, PlatformCheck{
				Platform: p.name, Message: msgCheckLoggedOut,
			}), sqlc.BotStatusError, msgCheckLoggedOut)
		}
		checked = append(checked, PlatformCheck{Platform: p.name, LoggedIn: true, Message: msgCheckOK})
	}
	s.logger.InfoContext(ctx, "account checked: still logged in", "bot", bot.Label, "platforms", len(checked))
	return CheckResult{LoggedIn: true, Status: string(bot.Status), Message: msgCheckOK, Platforms: checked}, nil
}

// stopChecked records an account the platform refused, exactly as a crawl does,
// so the admin and the next pass agree about it.
func (s *Service) stopChecked(ctx context.Context, q *sqlc.Queries, id int64, label, platform string, checked []PlatformCheck, status sqlc.BotStatus, message string) (CheckResult, error) {
	if err := q.StopBot(ctx, sqlc.StopBotParams{ID: id, Status: status, Message: &message}); err != nil {
		return CheckResult{}, err
	}
	s.logger.WarnContext(ctx, "account checked: the platform refused it", "bot", label, "platform", platform, "status", status)
	return CheckResult{LoggedIn: false, Status: string(status), Message: message, Platforms: checked}, nil
}

// LoginBot opens a browser window on this machine for a person to log the
// account in, and waits until they are done. Nothing they type passes through
// here: the session stays in the account's browser profile.
func (s *Service) LoginBot(ctx context.Context, botID int64) error {
	// The read side: other logins may run alongside, a crawl pass may not.
	if !s.busy.TryRLock() {
		return httpx.Conflict(msgBusy)
	}
	defer s.busy.RUnlock()

	bot, err := sqlc.New(s.pool).GetBot(ctx, botID)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NotFound(msgBotNotFound)
	}
	if err != nil {
		return err
	}
	dir, err := ProfileDir(s.profiles, bot.SecretRef)
	if err != nil {
		return httpx.Invalid("Invalid secret name")
	}
	// One window per profile, and only so many at once.
	if err := s.claimWindow(dir); err != nil {
		return err
	}
	defer s.releaseWindow(dir)

	err = s.browser.Login(ctx, dir, LoginWait)
	switch {
	case errors.Is(err, ErrLoginNotFinished):
		return httpx.Conflict(msgLoginAborted)
	case err != nil:
		s.logger.Error("login window failed", "bot", bot.Label, "err", err)
		return &httpx.Problem{Status: http.StatusBadGateway, Message: msgLoginFailed}
	}
	s.logger.Info("account logged in", "bot", bot.Label)
	return nil
}

// claimWindow books a login window for one profile: a profile cannot be opened
// twice, and no more than MaxLoginWindows may stand open together.
func (s *Service) claimWindow(dir string) error {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	if s.open[dir] {
		return httpx.Conflict(msgLoginOpen)
	}
	if len(s.open) >= MaxLoginWindows {
		return httpx.Conflict(msgTooManyLogin)
	}
	s.open[dir] = true
	return nil
}

// releaseWindow gives the profile's window back once the login is over.
func (s *Service) releaseWindow(dir string) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	delete(s.open, dir)
}

// Register mounts the admin's crawler buttons (editors only):
//
//	POST /admin/channels/{id}/crawl → 202 {"queued": true}: the crawl runs in the background
//	POST /admin/channels/crawl      → 202 {"queued": N}: every tracked channel, one after another
//	POST /admin/bots/{id}/login     → 204 once the person has logged in
//
// The login keeps the request open while the person logs in, so it extends
// the server's write deadline. svc is nil on a server that does not run the
// crawler; the routes then answer 503 with a message.
func Register(r *httpx.Router, svc *Service, authSvc *auth.Service, logger *slog.Logger) {
	protect := func(fn http.HandlerFunc) http.HandlerFunc {
		return authSvc.Require(logger, func(w http.ResponseWriter, req *http.Request) {
			if svc == nil {
				httpx.Error(w, http.StatusServiceUnavailable, msgDisabled)
				return
			}
			fn(w, req)
		})
	}

	r.Handle(http.MethodPost, "/admin/channels/crawl", protect(func(w http.ResponseWriter, req *http.Request) {
		n, err := svc.RequestCrawlAll(req.Context())
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, map[string]int{"queued": n})
	}))
	r.Handle(http.MethodPost, "/admin/channels/{id}/crawl", protect(func(w http.ResponseWriter, req *http.Request) {
		if err := svc.RequestCrawl(req.Context(), req.PathValue("id")); err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusAccepted, map[string]bool{"queued": true})
	}))
	r.Handle(http.MethodPost, "/admin/channels/crawl/cancel", protect(func(w http.ResponseWriter, req *http.Request) {
		n, err := svc.CancelAll(req.Context())
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]int{"cancelled": n})
	}))
	r.Handle(http.MethodPost, "/admin/bots/{id}/check", protect(func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(req.PathValue("id"), 10, 64)
		if err != nil {
			httpx.Error(w, http.StatusNotFound, msgBotNotFound)
			return
		}
		// Opening the platform and reading the page takes far longer than the server's
		// 15s WriteTimeout, which would cut the connection and leave the admin saying
		// "Cannot reach the data server" while the check was in fact still running.
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(CheckWait)); err != nil {
			logger.Warn("extend write deadline", "err", err)
		}
		res, err := svc.CheckBot(req.Context(), id)
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusOK, res)
	}))
	r.Handle(http.MethodPost, "/admin/threads/read", protect(func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			URL string `json:"url"`
		}
		if !httpx.DecodeJSON(w, req, &in) {
			return
		}
		// Opening the post and reading the page takes far longer than the server's
		// WriteTimeout, exactly as a bot check does.
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(ThreadsWait)); err != nil {
			logger.Warn("extend write deadline", "err", err)
		}
		res, err := svc.ReadThreadsPost(req.Context(), in.URL)
		if err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		httpx.JSON(w, http.StatusOK, res)
	}))
	r.Handle(http.MethodPost, "/admin/bots/{id}/login", protect(func(w http.ResponseWriter, req *http.Request) {
		id, err := strconv.ParseInt(req.PathValue("id"), 10, 64)
		if err != nil {
			httpx.Error(w, http.StatusNotFound, msgBotNotFound)
			return
		}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(LoginWait + 30*time.Second)); err != nil {
			logger.Warn("extend write deadline", "err", err)
		}
		if err := svc.LoginBot(req.Context(), id); err != nil {
			httpx.Respond(w, req, logger, nil, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}
