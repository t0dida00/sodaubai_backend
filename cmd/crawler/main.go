// Command crawler reads the tracked Facebook groups and stores their posts as
// drafts (DATABASE_URL). See internal/crawler.
//
//	go run ./cmd/crawler login -bot "Bot Sài Gòn 1"   # a person logs the account in, in a browser window
//	go run ./cmd/crawler run -once                    # crawl every due channel once
//	go run ./cmd/crawler run -once -group review-sg   # crawl one channel now
//	go run ./cmd/crawler run                          # keep crawling due channels
//
// Sessions are kept as one browser profile per account, named by the
// account's secret (secret_ref), in CRAWLER_PROFILE_DIR (default
// ~/.dramadar/crawler-profiles). CHROME_PATH picks the Chrome binary;
// CHROME_NO_SANDBOX=true is for a container.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/crawler"
	"dramadar-backend/internal/db"
	"dramadar-backend/internal/db/sqlc"
)

const usage = `usage: crawler login -bot LABEL | crawler run [-once] [-group ID] [-headed] [-scrolls N]`

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(os.Args[1:], logger); err != nil {
		logger.Error("crawler stopped", "err", err)
		os.Exit(1)
	}
}

func run(args []string, logger *slog.Logger) error {
	if len(args) == 0 || (args[0] != "login" && args[0] != "run") {
		return errors.New(usage)
	}
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	bot := fs.String("bot", "", "login: the bot account's name in the admin (required)")
	wait := fs.Duration("wait", crawler.LoginWait, "login: how long to wait for the person to log in")
	once := fs.Bool("once", false, "run: make one pass and exit")
	group := fs.String("group", "", "run: crawl only this channel id, now")
	headed := fs.Bool("headed", false, "run: show the browser window")
	scrolls := fs.Int("scrolls", crawler.DefaultScrolls, "run: how many times the feed is scrolled for older posts")
	every := fs.Duration("every", crawler.ScheduleEvery, "run: how often the due channels are looked for")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	profiles, err := crawler.DefaultProfileDir(os.Getenv("CRAWLER_PROFILE_DIR"))
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := db.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	chrome := crawler.Chrome{Headed: *headed, Scrolls: *scrolls, Path: os.Getenv("CHROME_PATH"), NoSandbox: os.Getenv("CHROME_NO_SANDBOX") == "true"}

	if cmd == "login" {
		if *bot == "" {
			return errors.New("-bot is required")
		}
		row, err := sqlc.New(pool).GetBotByLabel(ctx, *bot)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no bot account named %q: add it in the admin first", *bot)
		}
		if err != nil {
			return err
		}
		dir, err := crawler.ProfileDir(profiles, row.SecretRef)
		if err != nil {
			return err
		}
		logger.Info("log the account in in the browser window; it closes by itself when done", "bot", row.Label, "profile", dir)
		if err := chrome.Login(ctx, dir, *wait); err != nil {
			return err
		}
		logger.Info("logged in; activate the account in the admin if it is paused", "bot", row.Label)
		return nil
	}

	host, _ := os.Hostname()
	// One row per machine in the admin's worker list, whatever the number of runs.
	svc := crawler.NewService(pool, chrome, logger, profiles, "crawler-"+host)
	var groupID *string
	if *group != "" {
		groupID = group
	}

	if *once || groupID != nil {
		if err := svc.Heartbeat(ctx); err != nil {
			return err
		}
		res, err := svc.RunOnce(ctx, groupID)
		if err != nil {
			return err
		}
		logger.Info("pass done", "channels", res.Channels, "failed", res.Failed, "found", res.Found, "new", res.New)
		return nil
	}
	crawler.Loop(ctx, svc, *every, logger)
	return nil
}
