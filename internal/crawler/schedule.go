package crawler

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"
)

// ScheduleEvery is how often the schedule looks for channels that are due.
const ScheduleEvery = time.Minute

// ChannelTimeout is how long one channel may take. A browser that stops
// answering — a page that never settles, a window nobody closes — used to hold
// the pass for ever, since nothing above it set a deadline. The channel is
// given up on, recorded as failed, and the pass moves to the next one.
const ChannelTimeout = 5 * time.Minute

// MinChannelGap and MaxChannelGap bound the wait between two channels of one
// pass. The crawler drives a real browser through a social network, so it does
// not open one channel after another without pause; the wait is drawn anew
// each time, between these two, rather than being a fixed beat.
const (
	MinChannelGap = 2 * time.Minute
	MaxChannelGap = 5 * time.Minute
)

// sleep waits for d, or returns early when ctx is done.
func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// channelGap draws the wait before the next channel of a pass: somewhere
// between MinChannelGap and MaxChannelGap.
func channelGap() time.Duration {
	return MinChannelGap + time.Duration(rand.Int64N(int64(MaxChannelGap-MinChannelGap+1)))
}

// Loop crawls on a schedule until ctx is done: every interval it makes one
// pass (RunOnce) over the channels that are due, each at its own crawl
// interval (set per channel in the admin) counted from midnight, plus the channels an editor asked
// for with "Crawl now", which start a pass at once. It also keeps the worker's
// heartbeat, so the admin shows the crawler as online. A failed pass is logged
// and the next one is tried as usual.
func Loop(ctx context.Context, svc *Service, every time.Duration, logger *slog.Logger) {
	// The heartbeat runs on its own: a pass can take longer than the admin's "online" window.
	go func() {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			if err := svc.Heartbeat(ctx); err != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "crawler heartbeat", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()

	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		res, err := svc.RunOnce(ctx, nil)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.ErrorContext(ctx, "scheduled crawl", "err", err)
		case res.Channels+res.Failed > 0:
			logger.InfoContext(ctx, "scheduled crawl done", "channels", res.Channels, "failed", res.Failed, "found", res.Found, "new", res.New)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-svc.wake: // an editor asked for a crawl: do not wait for the next tick
		}
	}
}
