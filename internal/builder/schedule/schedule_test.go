package schedule

import (
	"net/url"
	"reflect"
	"testing"
	"time"
)

func TestRoundTrip(t *testing.T) {
	tests := []struct {
		cron     string
		freq     string
		describe string
	}{
		{"0 6 * * *", Daily, "Daily at 06:00"},
		{"30 7 * * 1-5", Weekdays, "Weekdays at 07:30"},
		{"15 18 * * 0,3", Weekly, "Every Wed, Sun at 18:15"},
		{"0 9 1,15 * *", Monthly, "Monthly on the 1st and 15th at 09:00"},
		{"0 9 2,3,22 * *", Monthly, "Monthly on the 2nd, 3rd and 22nd at 09:00"},
		{"*/15 * * * *", Custom, "Custom (*/15 * * * *)"},
		{"0 6 * 1 *", Custom, "Custom (0 6 * 1 *)"},
		{"0 6 1 * 1", Custom, "Custom (0 6 1 * 1)"},
		{"0 6 * * 1-3", Custom, "Custom (0 6 * * 1-3)"},
	}
	for _, tt := range tests {
		f := FromCron(tt.cron)
		if f.Frequency != tt.freq {
			t.Errorf("FromCron(%q).Frequency = %q, want %q", tt.cron, f.Frequency, tt.freq)
		}
		if got := Describe(tt.cron, func(hhmm string) string { return hhmm }); got != tt.describe {
			t.Errorf("Describe(%q) = %q, want %q", tt.cron, got, tt.describe)
		}
		if got, err := f.ToCron(); err != nil || got != tt.cron {
			t.Errorf("round trip %q: got %q, err=%v", tt.cron, got, err)
		}
	}
	// Every feed has a schedule: a new one starts daily at 06:00, and a
	// form without a frequency is a mistake.
	if got, _ := FromCron("").ToCron(); got != Default {
		t.Errorf("a new form = %q, want %q", got, Default)
	}
	if _, err := (Form{}).ToCron(); err == nil {
		t.Error("a form without a frequency should fail")
	}
}

func TestFromCronNormalises(t *testing.T) {
	f := FromCron("0 6 * * 7,1,1")
	if f.Frequency != Weekly || !reflect.DeepEqual(f.Weekdays, []int{0, 1}) {
		t.Errorf("got %+v", f)
	}
	if f := FromCron("  0   6 * * * "); f.Frequency != Daily {
		t.Errorf("extra spaces: got %+v", f)
	}
}

func TestFromValues(t *testing.T) {
	v := url.Values{
		"frequency": {"weekly"},
		"time":      {"07:05"},
		"weekday":   {"5", "1", "1", "9", "x"},
		"monthday":  {"31", "0"},
	}
	f := FromValues(v)
	if !reflect.DeepEqual(f.Weekdays, []int{1, 5}) || !reflect.DeepEqual(f.MonthDays, []int{31}) {
		t.Errorf("got %+v", f)
	}
	if got, err := f.ToCron(); err != nil || got != "5 7 * * 1,5" {
		t.Errorf("ToCron = %q, %v", got, err)
	}
}

func TestToCronErrors(t *testing.T) {
	for _, f := range []Form{
		{Frequency: Daily, Time: ""},
		{Frequency: Daily, Time: "25:00"},
		{Frequency: Daily, Time: "6pm"},
		{Frequency: Weekly, Time: "06:00"},
		{Frequency: Monthly, Time: "06:00"},
		{Frequency: Custom},
		{Frequency: "hourly", Time: "06:00"},
	} {
		if got, err := f.ToCron(); err == nil {
			t.Errorf("%+v: want error, got %q", f, got)
		}
	}
}

func TestOrdinal(t *testing.T) {
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 22: "22nd", 31: "31st"} {
		if got := Ordinal(n); got != want {
			t.Errorf("Ordinal(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestPrev(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	at := func(s string) time.Time {
		t, err := time.ParseInLocation("2006-01-02 15:04", s, ny)
		if err != nil {
			panic(err)
		}
		return t
	}
	for _, tt := range []struct {
		cron, now, want string
	}{
		{"0 6 * * *", "2026-10-22 07:00", "2026-10-22 06:00"},
		{"0 6 * * *", "2026-10-22 06:00", "2026-10-21 06:00"}, // strictly before
		{"0 6 * * *", "2026-10-22 05:59", "2026-10-21 06:00"},
		{"*/15 * * * *", "2026-10-22 10:15", "2026-10-22 10:00"},
		{"0 9 * * 1", "2026-10-22 12:00", "2026-10-19 09:00"},
		{"0 9 31 * *", "2026-10-22 12:00", "2026-08-31 09:00"},
		{"* * * * 1", "2026-10-22 12:00", "2026-10-19 23:59"}, // many runs, far back
		{"0 6 * * *", "2026-11-01 12:00", "2026-11-01 06:00"}, // after DST ends
		{"", "2026-10-22 12:00", ""},
		{"0 6 30 2 *", "2026-10-22 12:00", ""}, // never runs
		{"nonsense", "2026-10-22 12:00", ""},
	} {
		got := Prev(tt.cron, "America/New_York", at(tt.now))
		want := time.Time{}
		if tt.want != "" {
			want = at(tt.want)
		}
		if !got.Equal(want) {
			t.Errorf("Prev(%q, %s) = %v, want %v", tt.cron, tt.now, got, want)
		}
	}
}
