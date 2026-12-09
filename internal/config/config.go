// Package config loads the server configuration from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds every runtime setting of the server.
type Config struct {
	// Host is the address the HTTP server listens on (env HOST, default
	// 127.0.0.1: only this machine, where the frontend's server runs; set
	// 0.0.0.0 in a container or when the frontend is on another machine, and
	// then set INTERNAL_TOKEN too).
	Host string
	// Port is the TCP port the HTTP server listens on (env PORT, default 8080).
	Port int
	// InternalToken is the secret the frontend's server sends on every call
	// (env INTERNAL_TOKEN, at least 32 characters; empty: not required).
	InternalToken string
	// Requests a minute allowed per client (0 turns a limit off):
	// RATE_LIMIT_PUBLIC (posts, meta, media; default 300),
	// RATE_LIMIT_SEARCH_LOG (default 10) and RATE_LIMIT_LOGIN (default 10).
	RateLimitPublic, RateLimitSearchLog, RateLimitLogin int
	// ShutdownTimeout bounds how long graceful shutdown waits for in-flight
	// requests (env SHUTDOWN_TIMEOUT, Go duration syntax, default 10s).
	ShutdownTimeout time.Duration
	// DatabaseURL is the PostgreSQL connection string (env DATABASE_URL, required).
	DatabaseURL string
	// CrawlerEnabled makes the API run the Facebook crawler: every channel on
	// its schedule, and the admin's "crawl now" and "log in" buttons (env
	// CRAWLER_ENABLED, default false).
	// Only for a machine with Chrome where a person can see the login window.
	CrawlerEnabled bool
	// CrawlerProfileDir holds the accounts' browser profiles (env
	// CRAWLER_PROFILE_DIR, default ~/.dramadar/crawler-profiles).
	CrawlerProfileDir string
	// ChromePath is the Chrome binary (env CHROME_PATH, default: the installed one).
	ChromePath string
	// ChromeNoSandbox starts Chrome without its sandbox (env CHROME_NO_SANDBOX,
	// default false). Only in a container: see the crawler image.
	ChromeNoSandbox bool
	// TypeSafeAPIKey is the key of TypeSafe's Jev model (env TYPESAFE_API_KEY).
	// When set, the API labels new drafts as drama/breaking news or not
	// (internal/classifier); when empty, posts stay "unknown".
	TypeSafeAPIKey string
	// JevModel is the Jev model asked (env JEV_MODEL, default jev-latest).
	JevModel string
	// HFToken is a Hugging Face token (env HF_TOKEN). When set, the API runs
	// the analysis agents on new drafts: duplicates, topics, location,
	// participants (internal/analysis).
	HFToken string
	// HFModel is the model those agents ask (env HF_MODEL, default
	// meta-llama/Llama-3.3-70B-Instruct).
	HFModel string
	// MediaDir is the folder our own copies of crawled images and videos are
	// kept in (env MEDIA_DIR, default data/media under the working directory;
	// "off" keeps no copies).
	MediaDir string
	// MediaPublicURL is the address browsers reach those copies at, without a
	// trailing slash (env MEDIA_PUBLIC_URL, default /api/media: the frontend's
	// proxy to this API's /media route).
	MediaPublicURL string
	// TelegramBotToken and TelegramChatID (env TELEGRAM_BOT_TOKEN,
	// TELEGRAM_CHAT_ID) turn on notifications to the editors' Telegram chat
	// (internal/notify); both are needed. The token is a secret: keep it in
	// .env, never log it.
	TelegramBotToken, TelegramChatID string
	// TelegramWebhookSecret (env TELEGRAM_WEBHOOK_SECRET, at least 16
	// characters) turns on the buttons under a draft's Telegram message: the
	// bot posts presses to /telegram/<secret>, which only Telegram knows
	// (setWebhook). Empty: no webhook route, no buttons.
	TelegramWebhookSecret string
	// AdminBaseURL is the public address of the frontend (env ADMIN_BASE_URL,
	// e.g. https://dramadar.vn), used for the links in notifications; "" sends
	// them without links.
	AdminBaseURL string
}

// Load reads the configuration using os.Getenv.
func Load() (Config, error) {
	return load(os.Getenv)
}

// load reads the configuration from getenv, which tests can replace.
func load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Host:               "127.0.0.1",
		Port:               8080,
		ShutdownTimeout:    10 * time.Second,
		RateLimitPublic:    300,
		RateLimitSearchLog: 10,
		RateLimitLogin:     10,
	}
	if v := getenv("HOST"); v != "" {
		cfg.Host = v
	}
	cfg.InternalToken = getenv("INTERNAL_TOKEN")
	if cfg.InternalToken != "" && len(cfg.InternalToken) < 32 {
		return Config{}, fmt.Errorf("INTERNAL_TOKEN must have at least 32 characters")
	}
	for name, field := range map[string]*int{
		"RATE_LIMIT_PUBLIC": &cfg.RateLimitPublic, "RATE_LIMIT_SEARCH_LOG": &cfg.RateLimitSearchLog, "RATE_LIMIT_LOGIN": &cfg.RateLimitLogin,
	} {
		if v := getenv(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return Config{}, fmt.Errorf("invalid %s %q: must be a number of requests a minute, 0 for no limit", name, v)
			}
			*field = n
		}
	}

	if v := getenv("PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil || port < 1 || port > 65535 {
			return Config{}, fmt.Errorf("invalid PORT %q: must be an integer between 1 and 65535", v)
		}
		cfg.Port = port
	}

	cfg.DatabaseURL = getenv("DATABASE_URL")
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required, e.g. postgres://user:pass@localhost:5432/dramadar")
	}

	if v := getenv("SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("invalid SHUTDOWN_TIMEOUT %q: must be a positive duration such as 10s", v)
		}
		cfg.ShutdownTimeout = d
	}

	if v := getenv("CRAWLER_ENABLED"); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid CRAWLER_ENABLED %q: must be true or false", v)
		}
		cfg.CrawlerEnabled = on
	}
	cfg.CrawlerProfileDir = getenv("CRAWLER_PROFILE_DIR")
	cfg.ChromePath = getenv("CHROME_PATH")
	if v := getenv("CHROME_NO_SANDBOX"); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid CHROME_NO_SANDBOX %q: must be true or false", v)
		}
		cfg.ChromeNoSandbox = on
	}
	cfg.TypeSafeAPIKey = getenv("TYPESAFE_API_KEY")
	cfg.JevModel = getenv("JEV_MODEL")
	cfg.HFToken = getenv("HF_TOKEN")
	cfg.HFModel = getenv("HF_MODEL")
	cfg.TelegramBotToken = getenv("TELEGRAM_BOT_TOKEN")
	cfg.TelegramWebhookSecret = getenv("TELEGRAM_WEBHOOK_SECRET")
	if cfg.TelegramWebhookSecret != "" && len(cfg.TelegramWebhookSecret) < 16 {
		return Config{}, fmt.Errorf("TELEGRAM_WEBHOOK_SECRET must have at least 16 characters")
	}
	cfg.TelegramChatID = getenv("TELEGRAM_CHAT_ID")
	cfg.AdminBaseURL = getenv("ADMIN_BASE_URL")
	cfg.MediaDir = getenv("MEDIA_DIR")
	if cfg.MediaDir == "" {
		cfg.MediaDir = "data/media"
	}
	cfg.MediaPublicURL = strings.TrimRight(getenv("MEDIA_PUBLIC_URL"), "/")
	if cfg.MediaPublicURL == "" {
		cfg.MediaPublicURL = "/api/media"
	}

	return cfg, nil
}
