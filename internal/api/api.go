// Package api assembles the HTTP API: it mounts every feature under the
// versioned prefix and applies the global middleware.
package api

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/automation"
	"dramadar-backend/internal/bot"
	"dramadar-backend/internal/channel"
	"dramadar-backend/internal/crawler"
	"dramadar-backend/internal/dashboard"
	"dramadar-backend/internal/group"
	"dramadar-backend/internal/health"
	"dramadar-backend/internal/httpx"
	"dramadar-backend/internal/keyword"
	"dramadar-backend/internal/mediastore"
	"dramadar-backend/internal/monitor"
	"dramadar-backend/internal/newssource"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/postrequest"
	"dramadar-backend/internal/postview"
	"dramadar-backend/internal/review"
	"dramadar-backend/internal/searchlog"
	"dramadar-backend/internal/setting"
	"dramadar-backend/internal/takedown"
	"dramadar-backend/internal/tgreview"
	"dramadar-backend/internal/topic"
)

// Prefix is the versioned base path shared by every route.
const Prefix = "/api/v1"

// Deps are the services the routes need, built by NewDeps (or by tests).
// A nil service is fine as long as its routes are not called.
type Deps struct {
	Logger *slog.Logger
	Posts  *post.Service
	Groups *group.Service
	// Searches records public searches (POST /search-log).
	Searches *searchlog.Service

	// Admin side.
	Auth       *auth.Service
	Review     *review.Service
	Channels   *channel.Service
	News       *newssource.Service
	Topics     *topic.Service
	Bots       *bot.Service
	Automation *automation.Service
	Settings   *setting.Service
	Dashboard  *dashboard.Service
	// Crawler is nil on a server that does not run the crawler: its routes answer 503.
	Crawler *crawler.Service
	// Media keeps and serves our own copies of crawled media; nil when no store is configured.
	Media *mediastore.Service
	// Notify sends notifications to the editors; nil when not configured.
	Notify *notify.Service
	// Takedowns are the requests to take a post down.
	Takedowns *takedown.Service
	// Requests are the posts the public suggests.
	Requests *postrequest.Service
	// TelegramReview applies the presses on a draft's Telegram buttons; nil
	// without TelegramWebhookSecret (no webhook route then).
	TelegramReview *tgreview.Service
	// TelegramWebhookSecret is the secret in the webhook's path.
	TelegramWebhookSecret string
	// Keywords counts the clicks on the keywords suggested on the home page.
	Keywords *keyword.Service
	// Views counts the views of the public post pages (the dashboard's hot keywords).
	Views *postview.Service
	// Monitor reads the crawl log and the activity log.
	Monitor *monitor.Service
	// Security is who may call the API and how often; the zero value lets
	// everything through (tests).
	Security Security
}

// Security protects the API from abuse.
type Security struct {
	// InternalToken, when set, is required on every request but the health
	// check (header X-Internal-Token): only the frontend's server knows it,
	// and only then is its X-Client-IP header believed.
	InternalToken string
	// Requests a minute per client (0: no limit): public reads (posts, meta,
	// media), search log records, and login attempts.
	PublicPerMinute, SearchLogPerMinute, LoginPerMinute int
}

// NewDeps builds every service over pool. now is the clock of the public data
// ("today", lastUpdated) and of the admin stats; sessions always use real time.
func NewDeps(pool *pgxpool.Pool, logger *slog.Logger, now func() time.Time) Deps {
	settings := setting.NewService(pool)
	d := Deps{
		Logger:     logger,
		Posts:      post.NewService(post.NewPGStore(pool), now),
		Groups:     group.NewService(pool, now),
		Searches:   searchlog.NewService(pool, now),
		Auth:       auth.NewService(pool, time.Now),
		Review:     review.NewService(pool),
		Channels:   channel.NewService(pool),
		News:       newssource.NewService(pool),
		Topics:     topic.NewService(pool),
		Bots:       bot.NewService(pool),
		Automation: automation.NewService(pool, settings, now),
		Settings:   settings,
		// Without notifications until cmd/api sets them up (Deps.UseNotify)
		Takedowns: takedown.NewService(pool, nil),
		Requests:  postrequest.NewService(pool, nil),
		Keywords:  keyword.NewService(pool, time.Now),
		Views:     postview.NewService(pool, time.Now),
		Monitor:   monitor.NewService(pool, now),
	}
	d.Dashboard = dashboard.NewService(dashboard.Deps{
		Pool: pool, Review: d.Review, Bots: d.Bots, Automation: d.Automation, Views: d.Views,
		Settings: settings, Now: now,
	})
	return d
}

// UseNotify makes the services that send notifications use n.
func (d *Deps) UseNotify(pool *pgxpool.Pool, n *notify.Service) {
	d.Notify = n
	d.Takedowns = takedown.NewService(pool, n)
	d.Requests = postrequest.NewService(pool, n)
	d.TelegramReview = tgreview.NewService(d.Review, n, d.Logger)
}

// NewHandler builds the root handler of the API.
// To add a feature, create its package under internal/ and call its
// Register function here.
func NewHandler(d Deps) http.Handler {
	r := httpx.NewRouter(Prefix)

	health.Register(r)
	post.Register(r, d.Posts, d.Logger)
	group.Register(r, d.Groups, d.Logger)
	searchlog.Register(r, d.Searches, d.Logger)
	keyword.Register(r, d.Keywords, d.Logger)
	postview.Register(r, d.Views, d.Logger)

	auth.Register(r, d.Auth, d.Logger)
	review.Register(r, d.Review, d.Auth, d.Logger)
	channel.Register(r, d.Channels, d.Auth, d.Logger)
	newssource.Register(r, d.News, d.Auth, d.Logger)
	topic.Register(r, d.Topics, d.Auth, d.Logger)
	bot.Register(r, d.Bots, d.Auth, d.Logger)
	automation.Register(r, d.Automation, d.Auth, d.Logger)
	crawler.Register(r, d.Crawler, d.Auth, d.Logger)
	mediastore.Register(r, d.Media, d.Logger)
	setting.Register(r, d.Settings, d.Auth, d.Logger)
	dashboard.Register(r, d.Dashboard, d.Auth, d.Logger)
	takedown.Register(r, d.Takedowns, d.Auth, d.Logger)
	postrequest.Register(r, d.Requests, d.Auth, d.Logger)
	monitor.Register(r, d.Monitor, d.Auth, d.Logger)
	notify.Register(r, d.Notify, d.Auth, d.Logger)
	tgreview.Register(r, d.TelegramReview, d.TelegramWebhookSecret, d.Logger)

	return httpx.Chain(r,
		httpx.Logging(d.Logger, r.Path(health.Path)),
		httpx.Recover(d.Logger),
		httpx.SecureHeaders,
		httpx.Gate(d.Security.InternalToken, r.Path(health.Path)),
		httpx.RateLimit(limits(d.Security, r)),
	)
}

// TakedownPerMinute is the most takedown requests, and the most post
// suggestions, a client may send a minute.
const TakedownPerMinute = 3

// limits chooses the rate limit of a request. Editors' own requests (behind a
// session) have none: only logging in does.
func limits(s Security, r *httpx.Router) func(*http.Request) *httpx.RateLimiter {
	public := httpx.NewRateLimiter(s.PublicPerMinute, max(s.PublicPerMinute/3, 1), time.Now)
	search := httpx.NewRateLimiter(s.SearchLogPerMinute, max(s.SearchLogPerMinute/3, 1), time.Now)
	login := httpx.NewRateLimiter(s.LoginPerMinute, max(s.LoginPerMinute/2, 1), time.Now)
	// Takedown requests: a few a minute per client is plenty for a person (off when public limits are)
	takedowns := httpx.NewRateLimiter(min(s.PublicPerMinute, TakedownPerMinute), 2, time.Now)
	admin, healthPath := r.Path("/admin/"), r.Path(health.Path)
	return func(req *http.Request) *httpx.RateLimiter {
		switch path := req.URL.Path; {
		case req.Method == http.MethodPost && path == r.Path("/admin/login"):
			return login
		case req.Method == http.MethodPost && (path == r.Path("/search-log") || path == r.Path("/keyword-clicks")):
			return search
		case req.Method == http.MethodPost && (path == r.Path("/takedown-requests") || path == r.Path("/post-requests")):
			return takedowns
		case path == healthPath || strings.HasPrefix(path, admin):
			return nil
		default:
			return public
		}
	}
}
