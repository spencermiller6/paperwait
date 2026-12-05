package reader

import (
	"time"

	"paperwait/internal/store"
)

// The orders dates can be shown in, and the clocks times can.
const (
	MDY     = "mdy" // Saturday, December 5, 2026
	DMY     = "dmy" // Saturday, 5 December 2026
	YMD     = "ymd" // Saturday, 2026-12-05
	Clock12 = "12"  // 3:04 PM
	Clock24 = "24"  // 15:04
)

// Dates shows dates and times the way the account chose. An unknown order
// shows as MDY, and an unknown clock as 24-hour.
type Dates struct {
	order, clock string
}

// DatesOf is the account's choice of dates and times in set.
func DatesOf(set store.Settings) Dates { return Dates{order: set.DateOrder, clock: set.Clock} }

// layouts are each order's Go layouts: the long date, and the short one
// with and without its weekday.
var layouts = map[string][3]string{
	MDY: {"Monday, January 2, 2006", "Jan 2", "Mon Jan 2"},
	DMY: {"Monday, 2 January 2006", "2 Jan", "Mon 2 Jan"},
	YMD: {"Monday, 2006-01-02", "2006-01-02", "Mon 2006-01-02"},
}

func (d Dates) layout(i int) string {
	if l, ok := layouts[d.order]; ok {
		return l[i]
	}
	return layouts[MDY][i]
}

// Date is the long date, like "Saturday, December 5, 2026".
func (d Dates) Date(t time.Time) string { return t.Format(d.layout(0)) }

// Time is the time of day, like "15:04" or "3:04 PM".
func (d Dates) Time(t time.Time) string {
	if d.clock == Clock12 {
		return t.Format("3:04 PM")
	}
	return t.Format("15:04")
}

// DateTime is the short date and time, like "Dec 5, 15:04".
func (d Dates) DateTime(t time.Time) string { return t.Format(d.layout(1)) + ", " + d.Time(t) }

// DayTime is DateTime with the weekday, like "Sat Dec 5, 15:04".
func (d Dates) DayTime(t time.Time) string { return t.Format(d.layout(2)) + ", " + d.Time(t) }

// Clock shows a time of day written "15:04", as schedules keep it; one it
// can't read is shown as it is.
func (d Dates) Clock(hhmm string) string {
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return hhmm
	}
	return d.Time(t)
}
