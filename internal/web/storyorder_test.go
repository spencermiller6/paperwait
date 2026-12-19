package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"paperwait/internal/store"
)

// The story order, under Settings, is a list of keys in order, each ticked or
// not, with the date going either way.
func TestStoryOrderSetting(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	page := get(t, h, "/settings").body
	for _, want := range []string{`<div class="outline" data-reorder>`,
		`<input type="hidden" name="story_order" value="source">`,
		`<input type="checkbox" name="story_on" value="date" checked> Date</label>`,
		`<input type="checkbox" name="story_on" value="prefer" > Matches a prefer filter</label>`,
		`<input type="radio" name="story_date" value="newest" checked>`} {
		if !strings.Contains(page, want) {
			t.Errorf("the settings page should contain %s", want)
		}
	}
	// By default: source order, then newest first, with Prefer off last.
	if i, j, k := strings.Index(page, `value="source"`), strings.Index(page, `value="date"`), strings.Index(page, `value="prefer"`); !(i < j && j < k) {
		t.Error("the keys should be in the default order")
	}

	form := url.Values{"story_order": {"prefer", "date", "source"}, "story_on": {"prefer", "date"}, "story_date": {"oldest"}}
	if r := post(t, h, "/settings", form); message(r) != "Settings applied." {
		t.Fatalf("save: %q", message(r))
	}
	want := []store.SortKey{{Key: store.ByPrefer, On: true}, {Key: store.OldestFirst, On: true}, {Key: store.BySource}}
	if set, _ := st.GetSettings(ctx); len(set.StoryOrder) != 3 || set.StoryOrder[0] != want[0] || set.StoryOrder[1] != want[1] || set.StoryOrder[2] != want[2] {
		t.Errorf("saved %v, want %v", set.StoryOrder, want)
	}
	if page := get(t, h, "/settings").body; !strings.Contains(page, `<input type="radio" name="story_date" value="oldest" checked>`) {
		t.Error("the settings page should show the date going oldest first")
	}

	bad := url.Values{"story_order": {"prefer", "date", "date"}, "story_date": {"newest"}}
	if r := post(t, h, "/settings", bad); !strings.HasPrefix(message(r), `Choose "Matches a prefer filter"`) {
		t.Errorf("a key twice: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.StoryOrder[0] != want[0] {
		t.Error("a rejected order was saved")
	}
}
