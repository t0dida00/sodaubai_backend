package crawler

import (
	"context"
	"log/slog"
	"time"
)

// ScheduleEvery is how often the schedule looks for channels that are due.
const ScheduleEvery = time.Minute

// ScheduleStartHour is the hour (Vietnam time) of each day's first scheduled
// crawl. A channel is then crawled every crawl interval counted from that hour
// (05:00, 06:00, ... for the default of one hour) until midnight; between
// midnight and this hour only crawls asked for with "Crawl now" run.
const ScheduleStartHour = 5

// Loop crawls on a schedule until ctx is done: every interval it makes one
// pass (RunOnce) over the channels that are due, each at its own crawl
// interval (set per channel in the admin) counted from ScheduleStartHour, plus the channels an editor asked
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
