// Package scheduler publishes feeds on their cron schedules.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"

	"myfeed/internal/digest"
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

// maxCatchUp caps how many missed blocks of a feed are made at once, after
// being off for a while.
const maxCatchUp = 50

type Scheduler struct {
	Store    *store.Store
	Pipeline *pipeline.Pipeline
	Log      *slog.Logger

	// done is, for each scheduled feed, the end of the latest block it's
	// been dealt with up to, whether or not that had stories.
	done map[int64]time.Time
}

// Run blocks until ctx is cancelled. Each feed gets an edition for every
// block of its schedule as it ends, and after time off (or asleep), for the
// blocks it missed since its latest one. Feeds are re-read every tick, so
// changes made through the CLI take effect without a restart.
func (s *Scheduler) Run(ctx context.Context) error {
	s.done = map[int64]time.Time{}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		s.catchUp(ctx, time.Now())
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil
		}
	}
}

// catchUp makes the editions of blocks that have ended by now.
func (s *Scheduler) catchUp(ctx context.Context, now time.Time) {
	feeds, err := s.Store.ListFeeds(ctx)
	if err != nil {
		s.Log.Error("load feeds", "err", err)
		return
	}
	for _, f := range feeds {
		if Validate(f.Schedule, f.Timezone) != nil {
			continue
		}
		done, ok := s.done[f.ID]
		if !ok {
			// Carry on from the latest complete edition. A feed with none
			// starts with the next block to end.
			last, published, err := s.Store.LastBlockEnd(ctx, f.ID)
			if err != nil {
				s.Log.Error("load feed", "feed", f.Name, "err", err)
				continue
			}
			done = last
			if !published {
				done = schedule.Prev(f.Schedule, f.Timezone, now.Add(time.Second))
			}
			s.done[f.ID] = done
			s.Log.Info("scheduled", "feed", f.Name, "schedule", f.Schedule, "tz", f.Timezone,
				"next", schedule.Next(f.Schedule, f.Timezone, now).Format(time.RFC1123))
		}
		ends := digest.DueBlocks(f, done, now, maxCatchUp)
		if len(ends) == 0 {
			continue
		}
		// Done either way: a failure is logged rather than retried every tick.
		s.done[f.ID] = ends[len(ends)-1]
		results, err := s.Pipeline.PublishBlocks(ctx, f, ends)
		for i, res := range results {
			if res.Items == 0 {
				s.Log.Info("nothing new", "feed", f.Name, "block", ends[i].Format(time.RFC1123))
			} else {
				s.Log.Info("published", "feed", f.Name, "block", ends[i].Format(time.RFC1123), "items", res.Items, "to", res.Destination)
			}
		}
		if err != nil {
			s.Log.Error("publish failed", "feed", f.Name, "err", err)
		}
	}
}
