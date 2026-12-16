package builder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"

	"paperwait/internal/builder/schedule"
	"paperwait/internal/store"
)

// CheckFeedName checks a feed's name, its spaces trimmed, for making a feed
// or renaming one. Its schedule is checked by Validate.
func CheckFeedName(name string) error {
	if name == "" {
		return errors.New("a feed needs a name")
	}
	return nil
}

// CheckTimezone checks an account's time zone, an IANA name such as
// "Europe/Berlin".
func CheckTimezone(tz string) error {
	if _, err := time.LoadLocation(tz); tz == "" || err != nil {
		return fmt.Errorf("there's no time zone called %q", tz)
	}
	return nil
}

// Validate checks a schedule, running in the time zone tz. Every feed has a
// schedule, and it has to run.
func Validate(sched, tz string) error {
	if err := CheckTimezone(tz); err != nil {
		return err
	}
	if sched == "" {
		return errors.New("a feed needs a schedule")
	}
	if _, err := cron.ParseStandard(schedule.Spec(sched, tz)); err != nil {
		return fmt.Errorf("invalid schedule %q: %w", sched, err)
	}
	if schedule.Next(sched, tz, time.Now()).IsZero() {
		return fmt.Errorf("schedule %q never runs", sched)
	}
	return nil
}

// tick is how often the scheduler looks for blocks that have ended, so a
// feed is fetched at most this long after its run.
const tick = 15 * time.Second

type Scheduler struct {
	Store   *store.Store
	Builder *Builder
	Log     *slog.Logger
	// Announce, if set, is told when a block of a feed's schedule has ended
	// and been fetched, so its stories are stored.
	Announce func(ctx context.Context, feed store.Feed, blockEnd time.Time)

	// fetched is, for each feed, the latest block it's been fetched for, or
	// tried to be, so each is fetched once.
	fetched map[int64]time.Time
	// expired is when stories in expired editions were last deleted.
	expired time.Time
}

// expireEvery is how often the scheduler deletes the stories of editions
// that have expired.
const expireEvery = 24 * time.Hour

// Run blocks until ctx is canceled. When a block of a feed's schedule
// ends, or as soon as paperwait is running again after missing it, the feed's
// sources are fetched, so the block's stories are stored for reading, and
// the block is announced. Feeds of suspended accounts are skipped.
// Feeds are re-read every tick, so changes made in the web UI or by
// the CLI take effect without a restart.
func (s *Scheduler) Run(ctx context.Context) error {
	s.fetched = map[int64]time.Time{}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		s.expire(ctx, time.Now())
		s.fetch(ctx, time.Now())
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil
		}
	}
}

// expire deletes the stories of expired editions, when paperwait starts and
// then daily. A failure is logged and tried again the next day.
func (s *Scheduler) expire(ctx context.Context, now time.Time) {
	if !s.expired.IsZero() && now.Sub(s.expired) < expireEvery {
		return
	}
	s.expired = now
	n, err := s.Builder.Expire(ctx, now)
	if err != nil {
		s.Log.Error("expire stories", "err", err)
		return
	}
	if n > 0 {
		s.Log.Info("expired stories", "deleted", n)
	}
}

// fetch fetches each feed whose latest block ended since it was last
// fetched.
func (s *Scheduler) fetch(ctx context.Context, now time.Time) {
	feeds, err := s.Store.ListFeeds(ctx)
	if err != nil {
		s.Log.Error("load feeds", "err", err)
		return
	}
	zones := newZones(s.Store)
	for _, f := range feeds {
		tz, err := zones.of(ctx, f)
		if err != nil {
			s.Log.Error("load time zone", "feed", f.Name, "err", err)
			continue
		}
		if Validate(f.Schedule, tz) != nil {
			continue
		}
		end := LastRun(f, tz, now)
		fetched, seen := s.fetched[f.ID]
		if !seen {
			s.Log.Info("scheduled", "feed", f.Name, "schedule", f.Schedule, "tz", tz,
				"next", schedule.Next(f.Schedule, tz, now).Format(time.RFC1123))
			s.fetched[f.ID] = time.Time{}
		}
		if end.IsZero() || (seen && fetched.Equal(end)) {
			continue
		}
		// A suspended account's blocks pass unfetched, so when it's
		// resumed its feeds pick up at their next block, not the last
		// one missed.
		if f.Suspended {
			s.fetched[f.ID] = end
			continue
		}
		// Fetched either way: a failure is logged rather than retried every tick.
		s.fetched[f.ID] = end
		stats, err := s.Builder.RefreshFeed(ctx, f)
		if err != nil {
			s.Log.Error("fetch failed", "feed", f.Name, "err", err)
			continue
		}
		s.Log.Info("fetched", "feed", f.Name, "block", end.Format(time.RFC1123), "sources", stats.Sources,
			"failed", stats.Failed, "new", stats.NewItems)
		if s.Announce != nil {
			s.Announce(ctx, f, end)
		}
	}
}
