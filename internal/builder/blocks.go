package builder

import (
	"context"
	"time"

	"paperwait/internal/builder/schedule"
	"paperwait/internal/store"
)

// A scheduled feed's editions each cover one block of its schedule: the
// time from one run to the next, ending at the later run. A schedule runs
// in tz, its account's time zone.

// BlockOf returns the end of feed's block that t falls in: its first run at
// or after t.
func BlockOf(feed store.Feed, tz string, t time.Time) time.Time {
	return schedule.Next(feed.Schedule, tz, t.Add(-time.Second))
}

// IsRun reports whether t is a run of feed's schedule, so the end of one of
// its blocks.
func IsRun(feed store.Feed, tz string, t time.Time) bool {
	return !t.IsZero() && schedule.Prev(feed.Schedule, tz, t.Add(time.Second)).Equal(t)
}

// LastRun returns feed's latest run by now: the end of its latest block
// that has ended.
func LastRun(feed store.Feed, tz string, now time.Time) time.Time {
	return schedule.Prev(feed.Schedule, tz, now.Add(time.Second))
}

// Block is the period of feed's block that ends at the run end.
func Block(feed store.Feed, tz string, end time.Time) store.Period {
	return store.Period{Start: schedule.Prev(feed.Schedule, tz, end), End: end}
}

// zones looks up the time zone each account's feeds run in, its setting,
// once for each account.
type zones struct {
	st *store.Store // any account's
	by map[int64]string
}

func newZones(st *store.Store) *zones { return &zones{st: st, by: map[int64]string{}} }

// of returns the time zone feed's schedule runs in.
func (z *zones) of(ctx context.Context, feed store.Feed) (string, error) {
	if tz, ok := z.by[feed.UserID]; ok {
		return tz, nil
	}
	set, err := z.st.As(feed.UserID).GetSettings(ctx)
	if err != nil {
		return "", err
	}
	z.by[feed.UserID] = set.Timezone
	return set.Timezone, nil
}
