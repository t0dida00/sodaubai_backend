package crawler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/mediastore"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/setting"
	"dramadar-backend/internal/textmatch"
)

// ThreadsChannelID is the channel every Threads post is stored under. A post
// on Threads belongs to no group — there are none there — so they are gathered
// under one channel standing for the platform (migration 00027).
const ThreadsChannelID = "threads"

// ThreadsWait is how long reading one Threads post may take. Like a check, it
// has no pass behind it to stop a browser that hangs.
const ThreadsWait = 2 * time.Minute

// Messages of the Threads link reader (shown to editors, in English like the
// rest of the admin).
const (
	msgThreadsNotALink = "This is not the address of a single Threads post"
	msgUnknownPlatform = "This link is on a site the crawler cannot read. Only %s can be checked."
	// Every platform can be turned off in the settings, which is a way of
	// refusing every check. Saying "Only  can be checked" there reads as a bug.
	msgNoPlatforms      = "No platform can be checked: turn one on under Settings"
	msgPlatformOff      = "Links from %s are turned off in Settings"
	msgThreadsNoAccount = "No active bot account can open Threads. Add one under Bot accounts."
	msgThreadsFailed    = "Could not open the post on the crawler machine. See the server log for the reason."
	msgThreadsGone      = "The post could not be read: it may be deleted, private, or the page did not load"
	msgThreadsLoggedOut = "The bot account is not logged in any more"
	msgThreadsCheckpnt  = "The platform is asking the bot account to confirm its identity"
)

// ThreadsResult is what reading one Threads link produced.
type ThreadsResult struct {
	// PostID is the draft's id; it is the same when the link was read before.
	PostID string `json:"postId"`
	// Created is false when the post was already stored, so nothing new was made.
	Created bool `json:"created"`
	// Title is the draft's title, for the message shown to the editor.
	Title string `json:"title"`
}

// CheckReadable reports whether this address is one the crawler could read:
// its platform is known, turned on in the settings, and built. It reads only
// the settings, so the queue can refuse a link at the press instead of giving
// it a worker's turn only to fail a minute later.
func (s *Service) CheckReadable(ctx context.Context, rawURL string) error {
	allowed, err := s.allowedPlatforms(ctx)
	if err != nil {
		return err
	}
	if len(allowed) == 0 {
		return httpx.Invalid(msgNoPlatforms)
	}
	platform := PlatformOf(rawURL)
	if platform == "" {
		return httpx.Invalid(msgUnknownPlatform, strings.Join(allowed, ", "))
	}
	if !slices.Contains(allowed, platform) {
		return httpx.Invalid(msgPlatformOff, platform)
	}
	return nil
}

// ReadThreadsPost reads one Threads post from its address and stores it as a
// draft, which the classifier and the analysis agents then take up exactly as
// they take up a crawled post: nothing here judges the post.
//
// It opens the address with a bot account's session, as a crawl does, because
// a Threads post page carries no content for a signed-out reader: everything
// is loaded by the page's own code.
func (s *Service) ReadThreadsPost(ctx context.Context, rawURL string) (ThreadsResult, error) {
	// The address is judged before any browser starts: a link nothing here can read
	// must say so at once, rather than after half a minute of fetching.
	if err := s.CheckReadable(ctx, rawURL); err != nil {
		return ThreadsResult{}, err
	}

	link, ok := ParseThreadsURL(rawURL)
	if !ok {
		return ThreadsResult{}, httpx.Invalid(msgThreadsNotALink)
	}

	// The read side of busy, like a login or a check: this may not run beside a crawl pass.
	if !s.busy.TryRLock() {
		return ThreadsResult{}, httpx.Conflict(msgBusy)
	}
	defer s.busy.RUnlock()

	q := sqlc.New(s.pool)
	// Already read: the same link gives the same draft, so an editor pressing twice gets the first one.
	id := ThreadsIDPrefix + link.Code
	if existing, err := q.GetThreadsPostTitle(ctx, id); err == nil {
		return ThreadsResult{PostID: id, Created: false, Title: existing}, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return ThreadsResult{}, err
	}

	bot, err := s.threadsAccount(ctx, q)
	if err != nil {
		return ThreadsResult{}, err
	}
	dir, err := ProfileDir(s.profiles, bot.SecretRef)
	if err != nil {
		return ThreadsResult{}, httpx.Invalid("Invalid secret name")
	}
	// One browser per profile: a window open for a login is using this one.
	if err := s.claimWindow(dir); err != nil {
		return ThreadsResult{}, err
	}
	defer s.releaseWindow(dir)

	// It must end by itself: the browser can hang exactly as it does during a crawl.
	ctx, cancel := context.WithTimeout(ctx, ThreadsWait)
	defer cancel()

	page, err := s.browser.Fetch(ctx, dir, link.URL)
	if err != nil {
		s.logger.ErrorContext(ctx, "threads post failed", "url", link.URL, "err", err)
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgThreadsFailed}
	}
	switch page.State {
	case PageCheckpoint:
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgThreadsCheckpnt}
	case PageLoggedOut:
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgThreadsLoggedOut}
	}

	item, ok := ExtractThreadsPost(page.Payloads, link.Code)
	if !ok {
		s.logger.WarnContext(ctx, "threads post not found in the page", "url", link.URL)
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgThreadsGone}
	}
	// The address carries the author; the page is the better source, but a post
	// read without one still says who wrote it.
	if item.Author == "" {
		item.Author = link.Author
	}

	res, err := s.storeThreadsPost(ctx, q, link, item)
	if err != nil {
		return ThreadsResult{}, err
	}
	s.logger.InfoContext(ctx, "threads post stored", "url", link.URL, "post", res.PostID, "created", res.Created)
	return res, nil
}

// allowedPlatforms are the platforms a suggested link may be read from, from
// the settings. An editor turns one off there to refuse its links.
func (s *Service) allowedPlatforms(ctx context.Context) ([]string, error) {
	res, err := setting.NewService(s.pool).Get(ctx)
	if err != nil {
		return nil, err
	}
	return res.CheckPlatforms, nil
}

// storeThreadsPost writes the post as a draft, with its photos and videos.
func (s *Service) storeThreadsPost(ctx context.Context, q *sqlc.Queries, link ThreadsLink, it Item) (ThreadsResult, error) {
	id := ThreadsIDPrefix + link.Code
	title := Title(it.Text)
	hash := sha256.Sum256([]byte(it.Text))
	searchText := post.SearchText(post.Post{Summary: title, Source: post.Source{Group: "Threads"}})

	n, err := q.InsertThreadsPost(ctx, sqlc.InsertThreadsPostParams{
		ID: id, ExternalID: link.Code, Url: link.URL, PostedAt: it.PostedAt,
		Summary: title, Content: it.Text, ContentHash: hex.EncodeToString(hash[:]),
		SearchFolded: textmatch.Fold(searchText), Author: it.Author,
	})
	if err != nil {
		return ThreadsResult{}, err
	}
	if n == 0 {
		// Stored between the check above and here: the first one stands.
		return ThreadsResult{PostID: id, Created: false, Title: title}, nil
	}

	// Only addresses on the platform's media servers are kept, so a page cannot
	// make the site load another host.
	it.Images = slices.DeleteFunc(it.Images, func(img Image) bool { return !mediastore.IsSourceURL(img.URL) })
	it.Videos = slices.DeleteFunc(it.Videos, func(v Video) bool { return !mediastore.IsSourceURL(v.URL) })
	for i, img := range it.Images {
		if err := q.InsertCrawledMedia(ctx, sqlc.InsertCrawledMediaParams{
			PostID: id, ID: fmt.Sprintf("img%d", i+1), Position: int32(i), Type: "image", Src: img.URL,
			Width: int32(img.Width), Height: int32(img.Height),
		}); err != nil {
			return ThreadsResult{}, err
		}
	}
	for i, vid := range it.Videos {
		var poster *string
		if vid.Poster != "" && mediastore.IsSourceURL(vid.Poster) {
			poster = &vid.Poster
		}
		if err := q.InsertCrawledMedia(ctx, sqlc.InsertCrawledMediaParams{
			PostID: id, ID: fmt.Sprintf("vid%d", i+1), Position: int32(len(it.Images) + i), Type: "video",
			Src: vid.URL, Poster: poster, Width: int32(vid.Width), Height: int32(vid.Height),
		}); err != nil {
			return ThreadsResult{}, err
		}
	}
	return ThreadsResult{PostID: id, Created: true, Title: title}, nil
}

// threadsAccount picks an account to open Threads with: the active one used
// least recently, to spread the reading over them.
//
// Threads and Facebook are both Meta's, but a profile logged into Facebook is
// not thereby logged into Threads: the cookie stores are separate, so an
// account may well open one and not the other. Whether this profile's session
// works is only known when the page comes back (PageLoggedOut).
func (s *Service) threadsAccount(ctx context.Context, q *sqlc.Queries) (sqlc.BotAccount, error) {
	bots, err := q.ListBots(ctx)
	if err != nil {
		return sqlc.BotAccount{}, err
	}
	var chosen *sqlc.BotAccount
	for i := range bots {
		b := bots[i]
		if b.Status != sqlc.BotStatusActive {
			continue
		}
		if chosen == nil || lastUsedBefore(b, *chosen) {
			chosen = &b
		}
	}
	if chosen == nil {
		return sqlc.BotAccount{}, httpx.Conflict(msgThreadsNoAccount)
	}
	return *chosen, nil
}

// lastUsedBefore reports whether a was used longer ago than b; an account
// never used comes first.
func lastUsedBefore(a, b sqlc.BotAccount) bool {
	if a.LastUsedAt == nil {
		return true
	}
	if b.LastUsedAt == nil {
		return false
	}
	return a.LastUsedAt.Before(*b.LastUsedAt)
}
