package schedule

import (
	"time"

	"github.com/robfig/cron/v3"
)

// Spec builds the cron spec for a schedule evaluated in the given IANA zone.
func Spec(schedule, tz string) string {
	return "CRON_TZ=" + tz + " " + schedule
}

// parse returns nil for an empty or invalid schedule.
func parse(schedule, tz string) cron.Schedule {
	if schedule == "" {
		return nil
	}
	sched, err := cron.ParseStandard(Spec(schedule, tz))
	if err != nil {
		return nil
	}
	return sched
}

// Next returns the first run of schedule after t, or the zero time for an
// empty or invalid schedule, or one that won't run in the next five years.
func Next(schedule, tz string, t time.Time) time.Time {
	sched := parse(schedule, tz)
	if sched == nil {
		return time.Time{}
	}
	return sched.Next(t)
}

// Prev returns the last run of schedule before t, or the zero time if there's
// none in the last five years, or the schedule is empty or invalid.
func Prev(schedule, tz string, t time.Time) time.Time {
	sched := parse(schedule, tz)
	if sched == nil {
		return time.Time{}
	}
	// Cron only steps forwards, so look back further and further until a
	// run turns up, then step forwards to the last one before t.
	for back := time.Minute; back <= 5*366*24*time.Hour; back *= 2 {
		run := sched.Next(t.Add(-back))
		if run.IsZero() {
			return run
		}
		if !run.Before(t) {
			continue
		}
		for {
			after := sched.Next(run)
			if after.IsZero() || !after.Before(t) {
				return run
			}
			run = after
		}
	}
	return time.Time{}
}
