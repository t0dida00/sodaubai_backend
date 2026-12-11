package crawler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/mediastore"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/textmatch"
)

// FacebookLinkChannelID is the channel a checked Facebook post is stored under
// when its own group, page or profile is not a tracked channel (migration
// 00029). A post whose source is tracked is stored under that channel instead.
const FacebookLinkChannelID = "facebook-links"

// FacebookWait is how long reading one Facebook post may take, as ThreadsWait
// is for Threads: there is no pass behind it to stop a browser that hangs.
const FacebookWait = 2 * time.Minute

// Messages of the Facebook link reader (English, like the rest of the admin).
const (
	msgFacebookNotALink  = "This is not the address of a single Facebook post"
	msgFacebookNoAccount = "Choose a bot account to read the post with"
	msgFacebookBotGone   = "That bot account no longer exists"
	msgFacebookBotPaused = "That bot account is not active"
	msgFacebookFailed    = "Could not open the post on the crawler machine. See the server log for the reason."
	msgFacebookGone      = "The post could not be read: it may be deleted, private, or the page did not load"
	msgFacebookLoggedOut = "The bot account is not logged in any more"
	msgFacebookCheckpnt  = "The platform is asking the bot account to confirm its identity"
)

// ReadFacebookPost reads one Facebook post from its address with the bot
// account the editor chose, and stores it as a draft, which the classifier and
// the analysis agents then take up exactly as they take up a crawled post.
//
// The account is the editor's choice rather than this code's: a post is
// visible to some accounts and not others (a closed group, a blocked profile),
// so which session opens it is a decision only a person can make.
func (s *Service) ReadFacebookPost(ctx context.Context, rawURL string, botID int64) (ThreadsResult, error) {
	// The address is judged before any browser starts, as it is for Threads.
	if err := s.CheckReadable(ctx, rawURL); err != nil {
		return ThreadsResult{}, err
	}
	link, ok := ParseFacebookPostURL(rawURL)
	if !ok {
		return ThreadsResult{}, httpx.Invalid(msgFacebookNotALink)
	}

	// The read side of busy, like a login or a check: this may not run beside a crawl pass.
	if !s.busy.TryRLock() {
		return ThreadsResult{}, httpx.Conflict(msgBusy)
	}
	defer s.busy.RUnlock()

	q := sqlc.New(s.pool)
	// Already read: the same link gives the same draft back, so pressing twice makes one draft.
	// A pfbid address has no id of its own, so only an address that carries one can be matched here.
	if link.PostID != "" {
		id := FacebookIDPrefix + link.PostID
		if existing, err := q.GetThreadsPostTitle(ctx, id); err == nil {
			return ThreadsResult{PostID: id, Created: false, Title: existing}, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return ThreadsResult{}, err
		}
	}

	bot, err := s.checkAccount(ctx, q, botID)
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
	ctx, cancel := context.WithTimeout(ctx, FacebookWait)
	defer cancel()

	page, err := s.browser.Fetch(ctx, dir, link.URL)
	if err != nil {
		s.logger.ErrorContext(ctx, "facebook post failed", "url", link.URL, "err", err)
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgFacebookFailed}
	}
	switch page.State {
	case PageCheckpoint:
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgFacebookCheckpnt}
	case PageLoggedOut:
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgFacebookLoggedOut}
	}

	item, ok := ExtractFacebookPost(page.Payloads, link.PostID)
	if !ok || item.Text == "" {
		s.logger.WarnContext(ctx, "facebook post not found in the page", "url", link.URL)
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgFacebookGone}
	}

	res, err := s.storeFacebookPost(ctx, q, link, item)
	if err != nil {
		return ThreadsResult{}, err
	}
	s.logger.InfoContext(ctx, "facebook post stored", "url", link.URL, "post", res.PostID,
		"created", res.Created, "bot", bot.Label)
	return res, nil
}

// checkAccount takes the account the editor chose and refuses one that is gone
// or paused: a read with a paused session would only fail in the browser.
func (s *Service) checkAccount(ctx context.Context, q *sqlc.Queries, botID int64) (sqlc.GetBotForCheckRow, error) {
	if botID == 0 {
		return sqlc.GetBotForCheckRow{}, httpx.Invalid(msgFacebookNoAccount)
	}
	bot, err := q.GetBotForCheck(ctx, botID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sqlc.GetBotForCheckRow{}, httpx.Invalid(msgFacebookBotGone)
		}
		return sqlc.GetBotForCheckRow{}, err
	}
	if bot.Status != sqlc.BotStatusActive {
		return sqlc.GetBotForCheckRow{}, httpx.Conflict(msgFacebookBotPaused)
	}
	return bot, nil
}

// storeFacebookPost writes the post as a draft, with its photos and videos,
// under its own channel when that is tracked and under the links channel when
// it is not.
func (s *Service) storeFacebookPost(ctx context.Context, q *sqlc.Queries, link FacebookLink, it Item) (ThreadsResult, error) {
	// A pfbid address carries no id; the page gave the post's own, which is the one to store.
	external := link.PostID
	if external == "" {
		external = it.ExternalID
	}
	if external == "" {
		return ThreadsResult{}, &httpx.Problem{Status: http.StatusBadGateway, Message: msgFacebookGone}
	}
	id := FacebookIDPrefix + external

	// A post whose source is already followed belongs with that channel's posts.
	channel := FacebookLinkChannelID
	name := "Facebook"
	if link.Owner != "" {
		if found, err := q.FindChannelByOwner(ctx, link.Owner); err == nil {
			channel = found
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return ThreadsResult{}, err
		}
	}

	title := Title(it.Text)
	hash := sha256.Sum256([]byte(it.Text))
	searchText := post.SearchText(post.Post{Summary: title, Source: post.Source{Group: name}})

	n, err := q.InsertFacebookPost(ctx, sqlc.InsertFacebookPostParams{
		ID: id, GroupID: channel, ExternalID: external, Url: link.URL, PostedAt: it.PostedAt,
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
