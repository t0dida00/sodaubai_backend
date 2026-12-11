package postrequest

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
)

// CheckEvery is how often the worker looks for a check waiting. A press also
// wakes it, so this is only the fallback: it catches a check recorded while
// the worker was busy, and one left behind by a restart.
const CheckEvery = 5 * time.Second

// Reader reads one suggested post and stores it as a draft
// (crawler.Service.ReadThreadsPost; a fake in tests).
type Reader interface {
	ReadThreadsPost(ctx context.Context, url string) (postID string, created bool, err error)
	// ReadFacebookPost reads one Facebook post with the account the editor
	// chose: a post is visible to some accounts and not others.
	ReadFacebookPost(ctx context.Context, url string, botID int64) (postID string, created bool, err error)
}

// Readable reports whether a link is one the crawler could read at all: its
// platform is known, turned on, and built (crawler.Service.CheckReadable).
// It opens no browser, so the queue can refuse a link at the press rather
// than giving it a worker's turn only to fail a minute later.
type Readable interface {
	CheckReadable(ctx context.Context, url string) error
	// NeedsBot reports whether reading this link needs an account the editor
	// picked (a Facebook post), rather than any active one (a Threads post).
	NeedsBot(url string) bool
}

// msgCheckQueued is what an editor is told when a check is recorded. The read
// itself happens in the background, so nothing here waits for it.
const (
	msgNotFound = "Request not found"
	// msgPickBot is shown when a Facebook link is checked without an account:
	// the admin asks for one, so this only guards the API itself.
	msgPickBot = "Choose a bot account to read the post with"
)

// RequestCheck records that an editor wants this request's link read. It
// returns at once: the worker takes the check from the queue and the admin
// follows it, the way it follows a crawl.
//
// A request already waiting or being read is left as it is, so pressing twice
// does not queue a second read.
func (s *Service) RequestCheck(ctx context.Context, id int64, botID int64) error {
	q := sqlc.New(s.pool)
	r, err := q.GetPostRequest(ctx, id)
	if err != nil {
		return httpx.NotFound(msgNotFound)
	}
	// A link nothing can read is refused here, where the editor is still waiting for
	// an answer, instead of being queued and failing a minute later in the worker.
	if s.readable != nil {
		if err := s.readable.CheckReadable(ctx, r.Url); err != nil {
			return err
		}
		if botID == 0 && s.readable.NeedsBot(r.Url) {
			return httpx.Invalid(msgPickBot)
		}
	}
	var bot *int64
	if botID != 0 {
		bot = &botID
	}
	if _, err := q.RequestPostRequestCheck(ctx, sqlc.RequestPostRequestCheckParams{ID: id, BotID: bot}); err != nil {
		return err
	}
	s.wakeChecker()
	return nil
}

// RequestChecks records a read for every open request that has not been read
// yet ("Check all"). The worker reads them one after another, so the presses
// queue up instead of fighting over the browser. It returns how many were
// queued; pressing it again queues only what is genuinely left.
func (s *Service) RequestChecks(ctx context.Context, botID int64) (int64, error) {
	// Only the links something can read are queued: one nothing can read would take
	// a worker's turn and fail, and counting it would promise more than it reads.
	wanted, err := s.checkable(ctx)
	if err != nil {
		return 0, err
	}
	if len(wanted) == 0 {
		return 0, nil
	}
	var bot *int64
	if botID != 0 {
		bot = &botID
	}
	n, err := sqlc.New(s.pool).RequestPostRequestChecks(ctx, sqlc.RequestPostRequestChecksParams{Ids: wanted, BotID: bot})
	if err != nil {
		return 0, err
	}
	if n > 0 {
		s.wakeChecker()
	}
	return n, nil
}

// wakeChecker tells the worker a check is waiting, without blocking when it is
// already about to look.
func (s *Service) wakeChecker() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// CheckLoop reads the suggested posts whose check an editor asked for, one at
// a time, until ctx is done. One at a time on purpose: each read drives a real
// browser, and the crawler allows one window per profile.
//
// Checks left claimed by a restart are put back in the queue first, so a
// worker that stopped mid-read does not strand them.
func CheckLoop(ctx context.Context, svc *Service, reader Reader, every time.Duration, logger *slog.Logger) {
	q := sqlc.New(svc.pool)
	if n, err := q.ReleaseStartedPostRequestChecks(ctx); err != nil {
		logger.ErrorContext(ctx, "release started checks", "err", err)
	} else if n > 0 {
		logger.InfoContext(ctx, "checks put back in the queue after a restart", "count", n)
	}

	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		// Drain the queue before waiting again, so several presses are read one after another.
		for svc.checkNext(ctx, reader, logger) {
			if ctx.Err() != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-svc.wake:
		case <-tick.C:
		}
	}
}

// checkNext reads one waiting check; it reports whether there was one.
func (s *Service) checkNext(ctx context.Context, reader Reader, logger *slog.Logger) bool {
	q := sqlc.New(s.pool)
	row, err := q.TakeNextPostRequestCheck(ctx)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			logger.ErrorContext(ctx, "take next check", "err", err)
		}
		return false
	}

	// A Facebook link is read with the account the editor chose; a Threads one with any.
	var postID string
	var readErr error
	if s.readable != nil && s.readable.NeedsBot(row.Url) {
		var bot int64
		if row.CheckBotID != nil {
			bot = *row.CheckBotID
		}
		postID, _, readErr = reader.ReadFacebookPost(ctx, row.Url, bot)
	} else {
		postID, _, readErr = reader.ReadThreadsPost(ctx, row.Url)
	}
	args := sqlc.FinishPostRequestCheckParams{ID: row.ID}
	switch {
	case readErr != nil:
		// The editor is shown what the backend said, as they would have been shown it at once.
		message := readErr.Error()
		if p := new(httpx.Problem); errors.As(readErr, &p) {
			message = p.Message
		}
		args.CheckError = &message
		logger.WarnContext(ctx, "post request check failed", "request", row.ID, "err", readErr)
	default:
		args.PostID = &postID
		logger.InfoContext(ctx, "post request checked", "request", row.ID, "post", postID)
	}
	if err := q.FinishPostRequestCheck(context.WithoutCancel(ctx), args); err != nil {
		logger.ErrorContext(ctx, "finish check", "request", row.ID, "err", err)
	}
	return true
}
