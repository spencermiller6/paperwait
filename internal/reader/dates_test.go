package reader

import (
	"testing"
	"time"

	"paperwait/internal/store"
)

func TestDates(t *testing.T) {
	at := time.Date(2026, 12, 5, 18, 4, 0, 0, time.UTC)
	tests := []struct {
		order, clock                   string
		date, timeOfDay, dateTime, day string
	}{
		{MDY, Clock24, "Saturday, December 5, 2026", "18:04", "Dec 5, 18:04", "Sat Dec 5, 18:04"},
		{DMY, Clock12, "Saturday, 5 December 2026", "6:04 PM", "5 Dec, 6:04 PM", "Sat 5 Dec, 6:04 PM"},
		{YMD, Clock24, "Saturday, 2026-12-05", "18:04", "2026-12-05, 18:04", "Sat 2026-12-05, 18:04"},
		{"", "", "Saturday, December 5, 2026", "18:04", "Dec 5, 18:04", "Sat Dec 5, 18:04"}, // unknown: MDY, 24-hour
	}
	for _, tt := range tests {
		d := DatesOf(store.Settings{DateOrder: tt.order, Clock: tt.clock})
		if got := d.Date(at); got != tt.date {
			t.Errorf("%s Date = %q, want %q", tt.order, got, tt.date)
		}
		if got := d.Time(at); got != tt.timeOfDay {
			t.Errorf("%s/%s Time = %q, want %q", tt.order, tt.clock, got, tt.timeOfDay)
		}
		if got := d.DateTime(at); got != tt.dateTime {
			t.Errorf("%s/%s DateTime = %q, want %q", tt.order, tt.clock, got, tt.dateTime)
		}
		if got := d.DayTime(at); got != tt.day {
			t.Errorf("%s/%s DayTime = %q, want %q", tt.order, tt.clock, got, tt.day)
		}
	}
	twelve := DatesOf(store.Settings{Clock: Clock12})
	for in, want := range map[string]string{"00:00": "12:00 AM", "07:30": "7:30 AM", "12:15": "12:15 PM", "x": "x"} {
		if got := twelve.Clock(in); got != want {
			t.Errorf("Clock(%q) = %q, want %q", in, got, want)
		}
	}
}
