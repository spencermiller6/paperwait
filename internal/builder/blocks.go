package builder

import (
	"time"

	"paperwait/internal/builder/schedule"
	"paperwait/internal/store"
)

// A scheduled feed's editions each cover one block of its schedule: the
// time from one run to the next, ending at the later run.

// BlockOf returns the end of feed's block that t falls in: its first run at
// or after t.
func BlockOf(feed store.Feed, t time.Time) time.Time {
	return schedule.Next(feed.Schedule, feed.Timezone, t.Add(-time.Second))
}

// IsRun reports whether t is a run of feed's schedule, so the end of one of
// its blocks.
func IsRun(feed store.Feed, t time.Time) bool {
	return !t.IsZero() && schedule.Prev(feed.Schedule, feed.Timezone, t.Add(time.Second)).Equal(t)
}

// LastRun returns feed's latest run by now: the end of its latest block
// that has ended.
func LastRun(feed store.Feed, now time.Time) time.Time {
	return schedule.Prev(feed.Schedule, feed.Timezone, now.Add(time.Second))
}

// Block is the period of feed's block that ends at the run end.
func Block(feed store.Feed, end time.Time) store.Period {
	return store.Period{Start: schedule.Prev(feed.Schedule, feed.Timezone, end), End: end}
}
