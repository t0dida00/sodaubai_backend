// Command seed loads the frontend's mock data into the database (DATABASE_URL)
// for local development. It applies the migrations first.
//
//	go run ./cmd/seed               # shifts timestamps so the mock's "now" is the current time
//	go run ./cmd/seed -shift=false  # keeps the original timestamps
//	go run ./cmd/seed -reset        # deletes all existing content first
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"dramadar-backend/internal/db"
	"dramadar-backend/internal/seed"
)

func main() {
	file := flag.String("file", "testdata/mock/data.json", "seed data file (from tools/export-mock)")
	drafts := flag.String("drafts", "testdata/mock/drafts.json", "posts awaiting review; empty to skip")
	ops := flag.String("operations", "testdata/mock/operations.json", "crawler accounts, workers, runs and searches for the admin screens; empty to skip")
	shift := flag.Bool("shift", true, "move every timestamp so the mock's last update is now")
	reset := flag.Bool("reset", false, "delete all existing content before seeding")
	force := flag.Bool("force", false, "allow -reset on a database that is not on this machine")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	fail := func(msg string, err error) {
		logger.Error(msg, "err", err)
		os.Exit(1)
	}

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		logger.Error("DATABASE_URL is required")
		os.Exit(1)
	}

	data, err := seed.LoadFile(*file)
	if err != nil {
		fail("load seed data", err)
	}
	if *drafts != "" {
		if data.Drafts, err = seed.LoadDraftsFile(*drafts); err != nil {
			fail("load drafts", err)
		}
	}
	if *ops != "" {
		if data.Operations, err = seed.LoadOperationsFile(*ops); err != nil {
			fail("load operations", err)
		}
	}

	// -reset empties the database: refuse it on anything but a local one unless asked twice
	if *reset && !*force && !localDatabase(url) {
		logger.Error("refusing -reset on a database that is not on this machine; add -force if you really mean it")
		os.Exit(1)
	}

	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		fail("open database", err)
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool); err != nil {
		fail("migrate", err)
	}

	opts := seed.Options{Reset: *reset}
	if *shift {
		opts.Shift = time.Since(data.LastUpdated).Truncate(time.Minute)
	}
	if err := seed.Run(ctx, pool, data, opts); err != nil {
		fail("seed", err)
	}
	logger.Info("seeded", "groups", len(data.Groups), "posts", len(data.Posts), "drafts", len(data.Drafts), "shift", opts.Shift.String())
}

// localDatabase reports whether the connection string points at this machine.
func localDatabase(url string) bool {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return false
	}
	switch cfg.Host {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return strings.HasPrefix(cfg.Host, "/") // a Unix socket
}
