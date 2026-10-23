package digest

import (
	"time"

	"myfeed/internal/schedule"
	"myfeed/internal/store"
)

// A scheduled feed's editions each cover one block of its schedule: the
// time from one run to the next, ending at the later run.

// Block is the period of feed's block that ends at the run end.
func Block(feed store.Feed, end time.Time) store.Period {
	return store.Period{Start: schedule.Prev(feed.Schedule, feed.Timezone, end), End: end}
}
