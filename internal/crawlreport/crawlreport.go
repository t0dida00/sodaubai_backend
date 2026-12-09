// Package crawlreport tells the editors' Telegram chat how each crawl went: a
// failed one at once, with the reason; a successful one that found new posts
// once the classifier has labelled them, as "Crawled “channel”: r/i/u/total"
// (relevant / irrelevant / unknown / total) and the relevant ones listed, each
// title a link to the original post (on Facebook). A crawl that found nothing
// new sends nothing.
package crawlreport

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/crawler"
	"dramadar-backend/internal/db/sqlc"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/tgreview"
)

const (
	// MaxWait is how long a report waits for the classifier before it is sent
	// with the posts still unjudged counted as unknown.
	MaxWait = 10 * time.Minute
	// Poll is how often it looks whether the classifier is done.
	Poll = 20 * time.Second
	// TitleRunes is the most characters of a title shown.
	TitleRunes = 90
)

// Reporter sends the reports.
type Reporter struct {
	pool   *pgxpool.Pool
	notify *notify.Service
	logger *slog.Logger
	// Classifying says whether the classifier is labelling new drafts now; when
	// it is not, a report does not wait for labels.
	Classifying func(ctx context.Context) bool
	// MaxWait and Poll as above; tests shorten them.
	MaxWait, Poll time.Duration
	// Buttons sends every relevant draft its own message with Publish and
	// Reject buttons (only with a Telegram webhook: see internal/tgreview).
	Buttons bool
	// ctx bounds the reports waiting in the background (the server's life).
	ctx context.Context
}

// New creates a Reporter whose waiting reports stop with ctx.
func New(ctx context.Context, pool *pgxpool.Pool, n *notify.Service, logger *slog.Logger) *Reporter {
	return &Reporter{pool: pool, notify: n, logger: logger, MaxWait: MaxWait, Poll: Poll, ctx: ctx, Classifying: func(context.Context) bool { return false }}
}

// Crawled is the crawler's Report hook. A failure is told at once (unless the
// account was stopped, which the crawler tells itself); new posts are told in
// the background, once labelled.
func (r *Reporter) Crawled(rep crawler.Report) {
	key := fmt.Sprintf("crawl:%d", rep.RunID)
	switch {
	case rep.Failure != "":
		if rep.Stopped {
			return
		}
		r.notify.Once(r.ctx, key, fmt.Sprintf("❌ Crawl failed “%s”: %s", rep.Channel, rep.Failure), "/admin/channels")
	case len(rep.NewIDs) > 0:
		go r.send(key, rep)
	}
}

// send waits for the labels (at most MaxWait), then sends the report.
func (r *Reporter) send(key string, rep crawler.Report) {
	q := sqlc.New(r.pool)
	deadline := time.Now().Add(r.MaxWait)
	var posts []sqlc.ListReportedPostsRow
	for {
		var err error
		posts, err = q.ListReportedPosts(r.ctx, rep.NewIDs)
		if err != nil {
			if r.ctx.Err() == nil {
				r.logger.ErrorContext(r.ctx, "crawl report", "run", rep.RunID, "err", err)
			}
			return
		}
		if allChecked(posts) || !r.Classifying(r.ctx) || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-r.ctx.Done():
			return
		case <-time.After(r.Poll):
		}
	}
	r.notify.OnceBuilt(r.ctx, key, func(string) string { return Text(rep, posts) })

	// Each relevant draft also gets its own message, with the buttons that publish or reject it
	if !r.Buttons {
		return
	}
	for _, p := range posts {
		if p.Relevance != "relevant" || p.State != "draft" {
			continue
		}
		r.notify.OnceWithButtons(r.ctx, fmt.Sprintf("post-review:%s", p.ID), PostText(p), tgreview.Buttons(p.ID))
	}
}

// PostText is one draft's own message: its title, a link to the original
// post, and the channel it came from.
func PostText(p sqlc.ListReportedPostsRow) string {
	title := html.EscapeString(shorten(p.Summary))
	if u, err := url.Parse(p.Url); err == nil && (u.Scheme == "https" || u.Scheme == "http") {
		title = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(p.Url), title)
	}
	return "📝 " + title
}

func allChecked(posts []sqlc.ListReportedPostsRow) bool {
	for _, p := range posts {
		if !p.Checked {
			return false
		}
	}
	return true
}

// Text is the report of a successful crawl, as Telegram HTML: the counts per
// label (relevant/irrelevant/unknown/total), then every relevant post, each
// title a link to the original post (a title without a web address stays
// plain text).
func Text(rep crawler.Report, posts []sqlc.ListReportedPostsRow) string {
	counts := map[string]int{}
	var relevant []sqlc.ListReportedPostsRow
	for _, p := range posts {
		counts[p.Relevance]++
		if p.Relevance == "relevant" {
			relevant = append(relevant, p)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "✅ Crawled “%s”: %d/%d/%d/%d", html.EscapeString(rep.Channel), counts["relevant"], counts["irrelevant"], counts["unknown"], len(posts))
	// Every relevant post: a long list is sent as several messages (notify splits it)
	for _, p := range relevant {
		title := html.EscapeString(shorten(p.Summary))
		if u, err := url.Parse(p.Url); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			fmt.Fprintf(&b, "\n• %s", title)
			continue
		}
		fmt.Fprintf(&b, "\n• <a href=\"%s\">%s</a>", html.EscapeString(p.Url), title)
	}
	return b.String()
}

// shorten keeps a title on one line, at most TitleRunes characters.
func shorten(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return "(no title)"
	}
	if utf8.RuneCountInString(title) > TitleRunes {
		return strings.TrimSpace(string([]rune(title)[:TitleRunes-1])) + "…"
	}
	return title
}
