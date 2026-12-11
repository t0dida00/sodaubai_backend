// Command api runs the Sổ Đầu Bài HTTP API.
// It only wires the pieces together: config → logger → database → services → server.
// The schema must be up to date first (cmd/migrate).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"dramadar-backend/internal/alerts"
	"dramadar-backend/internal/analysis"
	"dramadar-backend/internal/api"
	"dramadar-backend/internal/classifier"
	"dramadar-backend/internal/config"
	"dramadar-backend/internal/crawler"
	"dramadar-backend/internal/crawlreport"
	"dramadar-backend/internal/db"
	"dramadar-backend/internal/hf"
	"dramadar-backend/internal/jev"
	"dramadar-backend/internal/keyword"
	"dramadar-backend/internal/mediastore"
	"dramadar-backend/internal/notify"
	"dramadar-backend/internal/post"
	"dramadar-backend/internal/postrequest"
	"dramadar-backend/internal/postview"
	"dramadar-backend/internal/review"
	"dramadar-backend/internal/searchlog"
	"dramadar-backend/internal/server"
	"dramadar-backend/internal/takedown"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("api stopped with error", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	deps := api.NewDeps(pool, logger, time.Now)

	// Notifications to the editors' Telegram chat, set up in the admin's settings (the
	// TELEGRAM_* variables stand in for what is not saved there)
	deps.UseNotify(pool, notify.NewService(pool, func(ctx context.Context) (notify.Config, error) {
		s, err := deps.Settings.Get(ctx)
		if err != nil {
			return notify.Config{}, err
		}
		token, err := deps.Settings.TelegramToken(ctx)
		if err != nil {
			return notify.Config{}, err
		}
		c := notify.Config{Enabled: s.TelegramEnabled, Token: token, ChatID: s.TelegramChatID, SiteURL: s.SiteURL}
		if c.Token == "" {
			c.Token = cfg.TelegramBotToken
		}
		if c.ChatID == "" {
			c.ChatID = cfg.TelegramChatID
		}
		if c.SiteURL == "" {
			c.SiteURL = cfg.AdminBaseURL
		}
		return c, nil
	}, logger))
	// Channels that keep failing, relevant drafts about to be rejected (sent only once Telegram is set up)
	go alerts.Loop(ctx, alerts.NewWatcher(pool, deps.Review, deps.Notify), alerts.Every, logger)

	if cfg.CrawlerEnabled {
		profiles, err := crawler.DefaultProfileDir(cfg.CrawlerProfileDir)
		if err != nil {
			return err
		}
		host, _ := os.Hostname()
		deps.Crawler = crawler.NewService(pool, crawler.Chrome{Scrolls: crawler.DefaultScrolls, Path: cfg.ChromePath, NoSandbox: cfg.ChromeNoSandbox}, logger, profiles, "crawler-"+host)
		deps.Crawler.Notify = deps.Notify
		// Each crawl's outcome goes to the editors' chat; new posts once the classifier has labelled them
		reporter := crawlreport.New(ctx, pool, deps.Notify, logger)
		reporter.Classifying = func(ctx context.Context) bool {
			if cfg.TypeSafeAPIKey == "" {
				return false
			}
			s, err := deps.Settings.Get(ctx)
			return err == nil && s.AutomationEnabled
		}
		reporter.Buttons = cfg.TelegramWebhookSecret != ""
		deps.Crawler.Report = reporter.Crawled
		// Crawl each channel automatically at its own interval
		go crawler.Loop(ctx, deps.Crawler, crawler.ScheduleEvery, logger)
		// Read the links an editor pressed "Check" on, one at a time, in the background:
		// a read drives a browser for about half a minute, far too long to hold the admin's
		// request open for.
		// A link nothing can read is refused at the press, before it takes a worker's turn.
		deps.Requests.UseReader(deps.Crawler)
		go postrequest.CheckLoop(ctx, deps.Requests, threadsReader{deps.Crawler}, postrequest.CheckEvery, logger)
		logger.Info("crawler enabled: scheduled crawls and the admin buttons", "profiles", profiles)
	}

	// Keywords of the published posts (kept up to date by every change to a published post)
	if err := deps.Keywords.RefreshAll(ctx); err != nil {
		return fmt.Errorf("post keywords: %w", err)
	}

	// Buttons under a draft's Telegram message publish or reject it (internal/tgreview)
	deps.TelegramWebhookSecret = cfg.TelegramWebhookSecret
	if cfg.TelegramWebhookSecret != "" {
		logger.Info("telegram review buttons enabled: POST /api/v1/telegram/<secret>")
		// Tell Telegram where to post the presses. Without this the buttons look dead:
		// they are drawn, but nothing ever reaches us. The address is the frontend's
		// proxy route, since only the frontend is reachable from the internet.
		go registerTelegramWebhook(ctx, deps, cfg, logger)
	}

	// Delete takedown requests 90 days after they were handled
	go takedown.PurgeLoop(ctx, deps.Takedowns, time.Hour, logger)
	// Dismiss post suggestions left open for 24 hours; delete them 90 days after they were handled
	go postrequest.PurgeLoop(ctx, deps.Requests, 10*time.Minute, logger)

	// Keep our own copy of crawled images and videos: the pages fall back to it when the source's address stops working
	post.MediaBaseURL = cfg.MediaPublicURL
	if cfg.MediaDir != "off" {
		dir, err := mediastore.NewDir(cfg.MediaDir)
		if err != nil {
			return fmt.Errorf("media store %q: %w", cfg.MediaDir, err)
		}
		deps.Media = mediastore.NewService(pool, dir, logger)
		go mediastore.Loop(ctx, deps.Media, mediastore.Every, mediastore.SweepEvery, logger)
		logger.Info("media store enabled: crawled images and videos are copied", "dir", cfg.MediaDir)
	}

	// Delete anonymous search keywords past the retention setting
	go searchlog.PurgeLoop(ctx, deps.Searches, func(ctx context.Context) (time.Duration, error) {
		s, err := deps.Settings.Get(ctx)
		return time.Duration(s.SearchLogRetentionDays) * 24 * time.Hour, err
	}, 6*time.Hour, logger)
	// Clicks on suggested keywords follow the same retention
	go keyword.PurgeLoop(ctx, deps.Keywords, func(ctx context.Context) (time.Duration, error) {
		s, err := deps.Settings.Get(ctx)
		return time.Duration(s.SearchLogRetentionDays) * 24 * time.Hour, err
	}, 6*time.Hour, logger)

	// Views of the post pages too
	go postview.PurgeLoop(ctx, deps.Views, func(ctx context.Context) (time.Duration, error) {
		s, err := deps.Settings.Get(ctx)
		return time.Duration(s.SearchLogRetentionDays) * 24 * time.Hour, err
	}, 6*time.Hour, logger)

	// Reject the crawled drafts no editor handled within 24 hours
	go review.RejectStaleLoop(ctx, deps.Review, 10*time.Minute, logger)

	// Delete rejected posts, with their media, once they have been rejected for 48 hours
	go review.PurgeRejectedLoop(ctx, deps.Review, time.Hour, logger)

	// Label new drafts as drama/breaking news or not, when a Jev key is configured.
	if cfg.TypeSafeAPIKey != "" {
		logger.Info("classifier enabled: new drafts are labelled relevant or irrelevant by Jev")
		model := jev.Client{Key: cfg.TypeSafeAPIKey, Model: cfg.JevModel}
		judge := classifier.Jev{Client: model}
		go classifier.Loop(ctx, classifier.NewService(pool, judge, logger), classifier.Every, classifier.RetryAfter, logger)
	}

	// Analyze new drafts in batches (duplicates, topics, location, participants), when a Hugging Face token is configured.
	if cfg.HFToken != "" {
		logger.Info("analysis enabled: duplicates, topics, location and participants of new drafts, every 15 minutes")
		model := hf.Client{Token: cfg.HFToken, Model: cfg.HFModel}
		svc := analysis.NewService(pool, model, logger)
		// Whether two look-alike posts tell the same story is asked to Jev when a key is configured
		if cfg.TypeSafeAPIKey != "" {
			svc.Reposts = analysis.JevReposts{Client: jev.Client{Key: cfg.TypeSafeAPIKey, Model: cfg.JevModel}}
			logger.Info("duplicate check: look-alike posts are judged by Jev")
		}
		go analysis.Loop(ctx, svc, analysis.Every, logger)
	}

	deps.Security = api.Security{
		InternalToken:   cfg.InternalToken,
		PublicPerMinute: cfg.RateLimitPublic, SearchLogPerMinute: cfg.RateLimitSearchLog, LoginPerMinute: cfg.RateLimitLogin,
	}
	if cfg.InternalToken == "" {
		logger.Warn("INTERNAL_TOKEN is not set: any client that reaches the API can call it, and rate limits count per connection address")
	}
	return server.Run(ctx, logger, cfg.Host, cfg.Port, cfg.ShutdownTimeout, api.NewHandler(deps))
}

// threadsReader lets the post-request worker read a link through the crawler,
// without the postrequest package depending on the crawler.
type threadsReader struct{ svc *crawler.Service }

func (r threadsReader) ReadThreadsPost(ctx context.Context, url string) (string, bool, error) {
	res, err := r.svc.ReadThreadsPost(ctx, url)
	return res.PostID, res.Created, err
}

func (r threadsReader) ReadFacebookPost(ctx context.Context, url string, botID int64) (string, bool, error) {
	res, err := r.svc.ReadFacebookPost(ctx, url, botID)
	return res.PostID, res.Created, err
}

// registerTelegramWebhook points the bot at our webhook on every start, so a
// new token, secret or domain takes effect by itself. It needs the public
// address (ADMIN_BASE_URL) and the bot's token from the settings, and only
// logs what went wrong: the API must start either way.
func registerTelegramWebhook(ctx context.Context, deps api.Deps, cfg config.Config, logger *slog.Logger) {
	if cfg.AdminBaseURL == "" {
		logger.Warn("telegram webhook not registered: ADMIN_BASE_URL is empty")
		return
	}
	s, err := deps.Notify.Settings(ctx)
	if err != nil {
		logger.Error("telegram webhook: settings", "err", err)
		return
	}
	if !s.Ready() {
		logger.Warn("telegram webhook not registered: no bot token or chat id in the settings")
		return
	}
	url := strings.TrimSuffix(cfg.AdminBaseURL, "/") + "/api/telegram/" + cfg.TelegramWebhookSecret
	tg := notify.Telegram{Token: s.Token, ChatID: s.ChatID}
	if err := tg.SetWebhook(ctx, url); err != nil {
		logger.Error("telegram webhook: setWebhook", "err", err)
		return
	}
	// The secret is part of the address, so log only the path it was set for
	logger.Info("telegram webhook registered", "path", "/api/telegram/<secret>")
}
