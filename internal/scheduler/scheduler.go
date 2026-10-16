// Package scheduler publishes feeds on their cron schedules.
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"

	"myfeed/internal/pipeline"
	"myfeed/internal/store"
)

const resyncInterval = time.Minute

// Spec builds the cron spec for a schedule evaluated in the given IANA zone.
func Spec(schedule, tz string) string {
	return "CRON_TZ=" + tz + " " + schedule
}

// Validate checks a schedule (empty means manual only) and timezone.
func Validate(schedule, tz string) error {
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", tz, err)
	}
	if schedule == "" {
		return nil
	}
	if _, err := cron.ParseStandard(Spec(schedule, tz)); err != nil {
		return fmt.Errorf("invalid schedule %q: %w", schedule, err)
	}
	return nil
}

// Next returns the first run of schedule after t, or the zero time for a
// manual (empty) or invalid schedule.
func Next(schedule, tz string, t time.Time) time.Time {
	if schedule == "" {
		return time.Time{}
	}
	sched, err := cron.ParseStandard(Spec(schedule, tz))
	if err != nil {
		return time.Time{}
	}
	return sched.Next(t)
}

type Scheduler struct {
	Store    *store.Store
	Pipeline *pipeline.Pipeline
	Log      *slog.Logger
}

type job struct {
	id   cron.EntryID
	spec string
}

// Run blocks until ctx is cancelled. Feed schedules are re-read every minute,
// so changes made through the CLI take effect without a restart.
func (s *Scheduler) Run(ctx context.Context) error {
	c := cron.New()
	jobs := map[int64]job{}

	sync := func() {
		feeds, err := s.Store.ListFeeds(ctx)
		if err != nil {
			s.Log.Error("load feeds", "err", err)
			return
		}
		seen := map[int64]bool{}
		for _, f := range feeds {
			if f.Schedule == "" {
				continue
			}
			seen[f.ID] = true
			spec := Spec(f.Schedule, f.Timezone)
			if j, ok := jobs[f.ID]; ok {
				if j.spec == spec {
					continue
				}
				c.Remove(j.id)
				delete(jobs, f.ID)
			}
			name, feedID := f.Name, f.ID
			id, err := c.AddFunc(spec, func() { s.publish(ctx, feedID) })
			if err != nil {
				s.Log.Error("bad schedule", "feed", name, "spec", spec, "err", err)
				continue
			}
			jobs[f.ID] = job{id: id, spec: spec}
			s.Log.Info("scheduled", "feed", name, "schedule", f.Schedule, "tz", f.Timezone,
				"next", c.Entry(id).Schedule.Next(time.Now()).Format(time.RFC1123))
		}
		for id, j := range jobs {
			if !seen[id] {
				c.Remove(j.id)
				delete(jobs, id)
			}
		}
	}

	sync()
	c.Start()
	ticker := time.NewTicker(resyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			sync()
		case <-ctx.Done():
			<-c.Stop().Done()
			return nil
		}
	}
}

// publish looks the feed up by ID, so a rename since it was scheduled is fine.
func (s *Scheduler) publish(ctx context.Context, feedID int64) {
	feed, err := s.Store.GetFeedByID(ctx, feedID)
	if err != nil {
		s.Log.Error("load feed", "feed", feedID, "err", err)
		return
	}
	name := feed.Name
	res, err := s.Pipeline.Publish(ctx, feed, false)
	switch {
	case err != nil:
		s.Log.Error("publish failed", "feed", name, "err", err)
	case res.Items == 0:
		s.Log.Info("nothing new", "feed", name)
	default:
		s.Log.Info("published", "feed", name, "items", res.Items, "to", res.Destination)
	}
}
