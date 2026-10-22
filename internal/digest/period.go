package digest

import (
	"slices"
	"time"

	"myfeed/internal/schedule"
	"myfeed/internal/store"
)

// A scheduled feed's editions each cover one block of its schedule: the
// time from one run to the next, ending at the later run.

// Current is what an edition of feed made at now covers, its block so far,
// and when that block ends.
func Current(feed store.Feed, now time.Time) (p store.Period, blockEnd time.Time) {
	start := schedule.Prev(feed.Schedule, feed.Timezone, now)
	if start.IsZero() {
		start = now // a schedule that hasn't run yet; Validate rules out ones that never will
	}
	return store.Period{Start: start, End: now}, schedule.Next(feed.Schedule, feed.Timezone, now)
}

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

// DueBlocks returns the ends of feed's blocks that end after after and by
// now, oldest first: at most max of them, the latest.
func DueBlocks(feed store.Feed, after, now time.Time, max int) []time.Time {
	var ends []time.Time
	// Runs fall on whole minutes, and Prev looks strictly before.
	for end := schedule.Prev(feed.Schedule, feed.Timezone, now.Add(time.Second)); !end.IsZero() && end.After(after) && len(ends) < max; end = schedule.Prev(feed.Schedule, feed.Timezone, end) {
		ends = append(ends, end)
	}
	slices.Reverse(ends)
	return ends
}
