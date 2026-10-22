package digest

import (
	"slices"
	"time"

	"myfeed/internal/schedule"
	"myfeed/internal/store"
)

// A scheduled feed's editions each cover one block of its schedule: the
// time from one run to the next, ending at the later run.

// Current is what an edition of feed made at now covers, and for a
// scheduled feed, the end of the block it's in. A scheduled feed's edition
// covers its block so far; one without a schedule covers the time since
// last, the end of its latest edition, or with none, maxAge (DefaultMaxAge
// if that isn't set).
func Current(feed store.Feed, last, now time.Time, maxAge time.Duration) (p store.Period, blockEnd time.Time) {
	if start := schedule.Prev(feed.Schedule, feed.Timezone, now); !start.IsZero() {
		return store.Period{Start: start, End: now}, schedule.Next(feed.Schedule, feed.Timezone, now)
	}
	if maxAge <= 0 {
		maxAge = DefaultMaxAge
	}
	start := last
	if start.IsZero() {
		start = now.Add(-maxAge)
	}
	return store.Period{Start: start, End: now}, time.Time{}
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
