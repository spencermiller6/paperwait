package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"paperwait/internal/builder/schedule"
	"paperwait/internal/store"
)

// The account's time zone, under Settings, is the one its feeds' schedules
// run in and its dates and times show in.
func TestTimezoneSetting(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, f.ID)
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "1", Title: "A story", Link: "https://example.com/1", PublishedAt: time.Now().AddDate(0, 0, -3)}})
	path := "/feeds/" + itoa(f.ID)

	if page := get(t, h, "/settings").body; !strings.Contains(page, `<select id="timezone" name="timezone" data-tz>`) ||
		!strings.Contains(page, `<option value="UTC" selected>UTC</option>`) {
		t.Errorf("the settings page should offer the time zone, UTC until it's set: %s", page)
	}
	if r := post(t, h, "/settings", url.Values{"timezone": {"Mars/Base"}}); message(r) != `There's no time zone called "Mars/Base".` {
		t.Errorf("an unknown zone: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.Timezone != "UTC" {
		t.Errorf("a rejected zone was saved: %q", set.Timezone)
	}

	if r := post(t, h, "/settings", url.Values{"timezone": {"America/New_York"}}); message(r) != "Settings applied." {
		t.Fatalf("save the zone: %q", message(r))
	}
	if page := get(t, h, "/settings").body; !strings.Contains(page, `<option value="America/New_York" selected>America/New_York</option>`) {
		t.Error("the settings page should show the chosen zone")
	}
	if page := get(t, h, path+"/settings").body; !strings.Contains(page, "Coming up (America/New_York)") {
		t.Errorf("the feed's next runs should be in the account's zone: %s", page)
	}
	// The latest edition ends at 06:00 in New York, and shows as 06:00.
	last := schedule.Prev(f.Schedule, "America/New_York", time.Now().Add(time.Second))
	if r := get(t, h, path+"/latest"); r.location != path+"/editions/"+last.UTC().Format("2006-01-02T15:04Z") {
		t.Errorf("latest = %q, want the block ending %v", r.location, last)
	}
	if page := get(t, h, "/editions").body; !strings.Contains(page, `<span class="meta">06:00</span>`) {
		t.Errorf("the editions page should show the time in the account's zone: %s", page)
	}
}
