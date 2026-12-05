// Package schedule converts between cron expressions and the simpler choices
// shown in the UI ("weekdays at 07:30", "monthly on the 1st and 15th").
package schedule

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Default is the schedule a feed gets when none is given: daily at 06:00.
const Default = "0 6 * * *"

// Frequencies, in the order the UI offers them.
const (
	Daily    = "daily"
	Weekdays = "weekdays"
	Weekly   = "weekly"
	Monthly  = "monthly"
	Custom   = "custom"
)

var Frequencies = []string{Daily, Weekdays, Weekly, Monthly, Custom}

// Form holds the picker's state. Fields that don't apply to Frequency are
// kept anyway, so switching back and forth in the UI doesn't lose them.
type Form struct {
	Frequency string
	Time      string // "HH:MM", 24-hour
	Weekdays  []int  // 0 = Sunday … 6 = Saturday, sorted
	MonthDays []int  // 1 … 31, sorted
	Cron      string // the raw expression, for Custom
}

// defaults is what a fresh picker shows.
func defaults() Form {
	return Form{Frequency: Daily, Time: "06:00", Weekdays: []int{1}, MonthDays: []int{1}}
}

// FromCron fills a Form from a 5-field cron expression. Anything the simple
// choices can't express comes back as Custom.
func FromCron(spec string) Form {
	f := defaults()
	spec = strings.Join(strings.Fields(spec), " ")
	if spec == "" {
		return f
	}
	f.Frequency, f.Cron = Custom, spec

	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return f
	}
	minute, okM := number(fields[0], 0, 59)
	hour, okH := number(fields[1], 0, 23)
	dom, month, dow := fields[2], fields[3], fields[4]
	if !okM || !okH || month != "*" {
		return f
	}
	at := fmt.Sprintf("%02d:%02d", hour, minute)

	switch {
	case dom == "*" && dow == "*":
		f.Frequency, f.Time = Daily, at
	case dom == "*" && dow == "1-5":
		f.Frequency, f.Time = Weekdays, at
	case dom == "*":
		if days, ok := numberList(dow, 0, 7); ok {
			for i, d := range days {
				days[i] = d % 7 // cron allows 7 for Sunday too
			}
			f.Frequency, f.Time, f.Weekdays = Weekly, at, sortedUnique(days)
		}
	case dow == "*":
		if days, ok := numberList(dom, 1, 31); ok {
			f.Frequency, f.Time, f.MonthDays = Monthly, at, sortedUnique(days)
		}
	}
	return f
}

// FromValues reads a Form from submitted form fields: frequency, time,
// weekday (repeated), monthday (repeated) and cron. A missing frequency or
// time is the default, daily at 06:00.
func FromValues(v url.Values) Form {
	f := Form{
		Frequency: v.Get("frequency"),
		Time:      strings.TrimSpace(v.Get("time")),
		Cron:      strings.Join(strings.Fields(v.Get("cron")), " "),
	}
	if !v.Has("frequency") {
		f.Frequency = Daily
	}
	if !v.Has("time") {
		f.Time = defaults().Time
	}
	for _, s := range v["weekday"] {
		if d, ok := number(s, 0, 6); ok {
			f.Weekdays = append(f.Weekdays, d)
		}
	}
	for _, s := range v["monthday"] {
		if d, ok := number(s, 1, 31); ok {
			f.MonthDays = append(f.MonthDays, d)
		}
	}
	f.Weekdays, f.MonthDays = sortedUnique(f.Weekdays), sortedUnique(f.MonthDays)
	return f
}

// ToCron returns the cron expression for the form. Custom expressions are
// returned as typed, to be checked by the scheduler.
func (f Form) ToCron() (string, error) {
	switch f.Frequency {
	case "":
		return "", errors.New("pick how often the feed comes out")
	case Custom:
		if f.Cron == "" {
			return "", errors.New("enter a cron expression, or pick another way to repeat")
		}
		return f.Cron, nil
	}

	hour, minute, err := parseTime(f.Time)
	if err != nil {
		return "", err
	}
	prefix := fmt.Sprintf("%d %d", minute, hour)
	switch f.Frequency {
	case Daily:
		return prefix + " * * *", nil
	case Weekdays:
		return prefix + " * * 1-5", nil
	case Weekly:
		if len(f.Weekdays) == 0 {
			return "", errors.New("pick at least one day of the week")
		}
		return prefix + " * * " + joinInts(f.Weekdays), nil
	case Monthly:
		if len(f.MonthDays) == 0 {
			return "", errors.New("pick at least one day of the month")
		}
		return prefix + " " + joinInts(f.MonthDays) + " * *", nil
	}
	return "", fmt.Errorf("unknown frequency %q", f.Frequency)
}

var dayNames = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// DayName is the short name for a weekday number (0 = Sunday).
func DayName(d int) string { return dayNames[d%7] }

// Describe turns a cron expression into words, e.g. "Weekdays at 07:30",
// with clock showing its time of day, written "15:04".
func Describe(spec string, clock func(hhmm string) string) string {
	f := FromCron(spec)
	at := " at " + clock(f.Time)
	switch f.Frequency {
	case Daily:
		return "Daily" + at
	case Weekdays:
		return "Weekdays" + at
	case Weekly:
		if len(f.Weekdays) == 7 {
			return "Daily" + at
		}
		names := make([]string, len(f.Weekdays))
		for i, d := range mondayFirst(f.Weekdays) {
			names[i] = DayName(d)
		}
		return "Every " + strings.Join(names, ", ") + at
	case Monthly:
		days := make([]string, len(f.MonthDays))
		for i, d := range f.MonthDays {
			days[i] = Ordinal(d)
		}
		return "Monthly on the " + joinWords(days) + at
	}
	return "Custom (" + f.Cron + ")"
}

// Ordinal returns "1st", "2nd", "11th", "23rd" and so on.
func Ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

// ---- helpers ----

func parseTime(s string) (hour, minute int, err error) {
	h, m, ok := strings.Cut(s, ":")
	hour, okH := number(h, 0, 23)
	minute, okM := number(m, 0, 59)
	if !ok || !okH || !okM {
		return 0, 0, fmt.Errorf("pick a time of day (got %q)", s)
	}
	return hour, minute, nil
}

// number parses a plain decimal within [lo, hi]. Cron syntax such as
// "*/5" or "1-3" is rejected so it falls through to Custom.
func number(s string, lo, hi int) (int, bool) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= lo && n <= hi
}

func numberList(s string, lo, hi int) ([]int, bool) {
	var out []int
	for part := range strings.SplitSeq(s, ",") {
		n, ok := number(part, lo, hi)
		if !ok {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

func sortedUnique(xs []int) []int {
	slices.Sort(xs)
	return slices.Compact(xs)
}

// mondayFirst orders weekdays Mon … Sun for display.
func mondayFirst(days []int) []int {
	out := slices.Clone(days)
	slices.SortFunc(out, func(a, b int) int { return (a+6)%7 - (b+6)%7 })
	return out
}

func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, ",")
}

// joinWords joins with commas and a final "and".
func joinWords(ws []string) string {
	if len(ws) <= 1 {
		return strings.Join(ws, "")
	}
	return strings.Join(ws[:len(ws)-1], ", ") + " and " + ws[len(ws)-1]
}
