// Package scheduler publishes feeds on their cron schedules.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"

	"myfeed/internal/pipeline"
	"myfeed/internal/schedule"
	"myfeed/internal/store"
)

// Validate checks a schedule and timezone. Every feed has a schedule, and
// it has to run.
func Validate(sched, tz string) error {
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", tz, err)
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

// tick is how often the scheduler looks for blocks that have ended, so an
// edition comes out at most this long after its run.
const tick = 15 * time.Second

type Scheduler struct {
	Store    *store.Store
	Pipeline *pipeline.Pipeline
	Log      *slog.Logger

	// tried is, for each feed, the latest block it's had an edition made
	// for, or tried to, so each is tried once.
	tried map[int64]time.Time
}

// Run blocks until ctx is cancelled. Each feed gets an edition of its
// latest block as the block ends, or as soon as myfeed is running again
// after missing it; blocks before that are left without one. Feeds are
// re-read every tick, so changes made through the CLI take effect without
// a restart.
func (s *Scheduler) Run(ctx context.Context) error {
	s.tried = map[int64]time.Time{}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		s.publish(ctx, time.Now())
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil
		}
	}
}

// publish makes the edition of each feed's latest block, if it hasn't got
// one.
func (s *Scheduler) publish(ctx context.Context, now time.Time) {
	feeds, err := s.Store.ListFeeds(ctx)
	if err != nil {
		s.Log.Error("load feeds", "err", err)
		return
	}
	for _, f := range feeds {
		if Validate(f.Schedule, f.Timezone) != nil {
			continue
		}
		end := schedule.Prev(f.Schedule, f.Timezone, now.Add(time.Second))
		tried, seen := s.tried[f.ID]
		if !seen {
			s.Log.Info("scheduled", "feed", f.Name, "schedule", f.Schedule, "tz", f.Timezone,
				"next", schedule.Next(f.Schedule, f.Timezone, now).Format(time.RFC1123))
			s.tried[f.ID] = time.Time{}
		}
		if end.IsZero() || (seen && tried.Equal(end)) {
			continue
		}
		// Tried either way: a failure is logged rather than retried every tick.
		s.tried[f.ID] = end
		e, _, err := s.Pipeline.Latest(ctx, f, now)
		if err != nil {
			s.Log.Error("publish failed", "feed", f.Name, "err", err)
			continue
		}
		s.Log.Info("edition", "feed", f.Name, "block", e.BlockEnd.Format(time.RFC1123), "items", e.ItemCount, "to", e.Destination)
	}
}
