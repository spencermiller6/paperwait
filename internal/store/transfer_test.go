package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCopyAndMoveSources(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	fields, _ := st.ListFields(ctx)
	author := fields[0]
	filters, _ := st.ListFilters(ctx)
	shorts := filters[0]

	from, _ := st.CreateFeed(ctx, "From", "", "UTC")
	to, _ := st.CreateFeed(ctx, "To", "", "UTC")
	local, _ := st.EnsureSection(ctx, from.ID, []string{"News", "Local"})
	st.AddSource(ctx, from.ID, SourceFields{URL: "http://a", Title: "A", SectionID: local, MaxPerSource: 3,
		Values: map[int64]string{author.ID: "Ann"}})
	st.AddSource(ctx, from.ID, SourceFields{URL: "http://b", Title: "B"})
	st.AddSource(ctx, from.ID, SourceFields{URL: "http://c", Title: "C"})
	st.AddSource(ctx, to.ID, SourceFields{URL: "http://c", Title: "Already here"})
	srcs, _ := st.ListSources(ctx, from.ID)
	a, b := srcs[0], srcs[1]
	st.SetSourceChoices(ctx, a.ID, Choices{shorts.ID: true})
	st.UpsertItems(ctx, a.ID, []NewItem{{GUID: "1", Title: "story", PublishedAt: time.Now()}})
	st.RecordFetch(ctx, a.ID, "A's own title", "", "", nil)

	names := func(feedID int64) string {
		srcs, _ := st.ListSources(ctx, feedID)
		var out []string
		for _, s := range srcs {
			out = append(out, s.DisplayName()+"@"+s.SectionName())
		}
		return strings.Join(out, ",")
	}

	// Copying everything skips the URL the other feed has.
	res, err := st.CopySources(ctx, from.ID, to.ID, nil)
	if err != nil || res.Done != 2 || len(res.Skipped) != 1 || res.Skipped[0].URL != "http://c" {
		t.Fatalf("copy all = %+v, err=%v", res, err)
	}
	if got := names(to.ID); got != "Already here@,A@News / Local,B@" {
		t.Errorf("after copy: %s", got)
	}
	if got := names(from.ID); got != "A@News / Local,B@,C@" {
		t.Errorf("copying changed the original feed: %s", got)
	}
	copied, _ := st.ListSources(ctx, to.ID)
	ca := copied[1]
	if ca.ID == a.ID || ca.MaxPerSource != 3 || ca.Values[author.ID] != "Ann" || ca.FeedTitle != "A's own title" ||
		ca.LastFetchedAt.IsZero() {
		t.Errorf("copy lost something: %+v", ca)
	}
	if c, _ := st.SourceChoices(ctx, to.ID); !c[ca.ID][shorts.ID] {
		t.Errorf("copy lost its filter choice: %+v", c)
	}
	if items, _ := st.PeriodItems(ctx, to.ID, Period{End: time.Now().Add(time.Minute)}, 0); len(items) != 1 {
		t.Errorf("copy should bring the stories fetched so far: %+v", items)
	}
	// Copying again finds everything there.
	if res, _ := st.CopySources(ctx, from.ID, to.ID, nil); res.Done != 0 || len(res.Skipped) != 3 {
		t.Errorf("copy again = %+v", res)
	}

	// Moving takes chosen sources, with everything about them.
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")
	res, err = st.MoveSources(ctx, from.ID, other.ID, []int64{a.ID, b.ID})
	if err != nil || res.Done != 2 || len(res.Skipped) != 0 {
		t.Fatalf("move = %+v, err=%v", res, err)
	}
	if got := names(from.ID); got != "C@" {
		t.Errorf("after move, from: %s", got)
	}
	if got := names(other.ID); got != "A@News / Local,B@" {
		t.Errorf("after move, other: %s", got)
	}
	moved, _ := st.ListSources(ctx, other.ID)
	if moved[0].ID != a.ID || moved[0].Values[author.ID] != "Ann" {
		t.Errorf("moved source changed: %+v", moved[0])
	}
	if c, _ := st.SourceChoices(ctx, other.ID); !c[a.ID][shorts.ID] {
		t.Errorf("move lost the filter choice: %+v", c)
	}
	if items, _ := st.PeriodItems(ctx, other.ID, Period{End: time.Now().Add(time.Minute)}, 0); len(items) != 1 {
		t.Errorf("move should bring the stories: %+v", items)
	}
	// A move that would clash leaves the source where it is.
	if res, _ := st.MoveSources(ctx, other.ID, to.ID, []int64{a.ID}); res.Done != 0 || len(res.Skipped) != 1 {
		t.Errorf("clashing move = %+v", res)
	}
	if got := names(other.ID); got != "A@News / Local,B@" {
		t.Errorf("clashing move changed the feed: %s", got)
	}

	for _, tt := range []struct {
		name     string
		from, to int64
		ids      []int64
	}{
		{"same feed", from.ID, from.ID, nil},
		{"missing feed", from.ID, 999, nil},
		{"another feed's source", from.ID, to.ID, []int64{a.ID}},
	} {
		if _, err := st.CopySources(ctx, tt.from, tt.to, tt.ids); err == nil {
			t.Errorf("%s: want an error", tt.name)
		}
	}
	if _, err := st.MoveSources(ctx, from.ID, 999, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing feed: got %v, want ErrNotFound", err)
	}
}
