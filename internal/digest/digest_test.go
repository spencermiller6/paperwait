package digest

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"myfeed/internal/store"
)

func TestBuildAndRender(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, _ := st.CreateFeed(ctx, "Morning <Post>", "", "UTC")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a/feed", Title: "Wire"})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://b/feed", Title: "Chatty", MaxPerSource: 2})
	srcs, _ := st.ListSources(ctx, feed.ID)

	now := time.Now()
	var items []store.NewItem
	for i := 0; i < 15; i++ {
		items = append(items, store.NewItem{
			GUID: string(rune('a' + i)), Title: "story", Link: "http://x/" + string(rune('a'+i)),
			PublishedAt: now.Add(-time.Duration(i) * time.Minute),
		})
	}
	st.UpsertItems(ctx, srcs[1].ID, items)
	items[0].Title = "<script>alert(1)</script>"
	st.UpsertItems(ctx, srcs[0].ID, items)

	// Each source gets its own limit, else the feed's, else the global one.
	count := func() []int {
		feed, _ = st.GetFeedByID(ctx, feed.ID)
		d, err := Build(ctx, st, feed, store.Period{Start: now.Add(-72 * time.Hour), End: now}, now)
		if err != nil {
			t.Fatal(err)
		}
		var n []int
		for _, g := range d.Body.Sources {
			n = append(n, len(g.Entries))
		}
		return n
	}
	if got := count(); fmt.Sprint(got) != "[10 2]" {
		t.Errorf("default limits: %v", got)
	}
	st.SaveSettings(ctx, store.Settings{MaxPerSource: 12})
	if got := count(); fmt.Sprint(got) != "[12 2]" {
		t.Errorf("global limit: %v", got)
	}
	st.SetFeedMaxPerSource(ctx, feed.ID, 5)
	if got := count(); fmt.Sprint(got) != "[5 2]" {
		t.Errorf("feed limit: %v", got)
	}

	d, err := Build(ctx, st, feed, store.Period{Start: now.Add(-72 * time.Hour), End: now}, now)
	if err != nil {
		t.Fatal(err)
	}
	if d.Empty() || d.Count() != 7 {
		t.Fatalf("want 7 items, got %d", d.Count())
	}

	msg, err := d.Render()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.HTML, "<script>alert") || strings.Contains(msg.HTML, "Morning <Post>") {
		t.Error("HTML output is not escaped")
	}
	if !strings.Contains(msg.Text, "WIRE") || !strings.Contains(msg.Subject, "Morning <Post>") {
		t.Errorf("unexpected text/subject: %q / %q", msg.Text, msg.Subject)
	}
}

func TestBuildEmpty(t *testing.T) {
	ctx := context.Background()
	st, _ := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	d, err := Build(ctx, st, feed, store.Period{End: time.Now()}, time.Now())
	if err != nil || !d.Empty() {
		t.Fatalf("empty=%v err=%v", d.Empty(), err)
	}
}

func TestBuildNestsSections(t *testing.T) {
	ctx := context.Background()
	st, _ := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	tech, _ := st.CreateSection(ctx, feed.ID, 0, "Tech")
	golang, _ := st.CreateSection(ctx, feed.ID, tech.ID, "Go")
	st.CreateSection(ctx, feed.ID, tech.ID, "Empty")
	news, _ := st.CreateSection(ctx, feed.ID, 0, "News")
	st.MoveSection(ctx, feed.ID, news.ID, true)
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://go", Title: "Go Blog", SectionID: golang.ID})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://top", Title: "Top"})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://wire", Title: "Wire", SectionID: news.ID})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://quiet", Title: "Quiet", SectionID: news.ID})
	srcs, _ := st.ListSources(ctx, feed.ID)
	now := time.Now()
	for _, src := range srcs[:3] { // Quiet has nothing new
		st.UpsertItems(ctx, src.ID, []store.NewItem{{GUID: "1", Title: src.Title + " story", PublishedAt: now}})
	}

	d, err := Build(ctx, st, feed, store.Period{Start: now.Add(-72 * time.Hour), End: now}, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var walk func(s Section)
	walk = func(s Section) {
		if s.Level > 0 {
			got = append(got, strings.Repeat("#", s.Level)+s.Name)
		}
		for _, g := range s.Sources {
			got = append(got, g.Source)
		}
		for _, c := range s.Sections {
			walk(c)
		}
	}
	walk(d.Body)
	// Top-level sources come first; sections follow in order, and ones with
	// nothing new (Empty, Quiet) are left out.
	want := []string{"Top", "#News", "Wire", "#Tech", "##Go", "Go Blog"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %q, want %q", got, want)
	}

	// Grouped by a field, sections are ignored: one heading per value, then Other.
	fields, _ := st.ListFields(ctx)
	st.EditSources(ctx, feed.ID, []store.SourceEdit{
		{ID: srcs[0].ID, SourceFields: store.SourceFields{URL: "http://go", Title: "Go Blog", SectionID: golang.ID,
			Values: map[int64]string{fields[0].ID: "Rob"}}},
		{ID: srcs[2].ID, SourceFields: store.SourceFields{URL: "http://wire", Title: "Wire", SectionID: news.ID,
			Values: map[int64]string{fields[0].ID: "ann"}}},
	})
	st.SetFeedLayout(ctx, feed.ID, store.GroupByField(fields[0].ID))
	grouped, _ := st.GetFeedByID(ctx, feed.ID)
	if d, err = Build(ctx, st, grouped, store.Period{Start: now.Add(-72 * time.Hour), End: now}, now); err != nil {
		t.Fatal(err)
	}
	got = nil
	walk(d.Body)
	if want := []string{"#ann", "Wire", "#Rob", "Go Blog", "#Other", "Top"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("grouped: got %q, want %q", got, want)
	}
	st.SetFeedLayout(ctx, feed.ID, store.LayoutSections)
	d, _ = Build(ctx, st, feed, store.Period{Start: now.Add(-72 * time.Hour), End: now}, now)

	msg, _ := d.Render()
	if !strings.Contains(msg.Text, "# Tech\n\n## Go\n\n== GO BLOG ==") {
		t.Errorf("text should nest headings:\n%s", msg.Text)
	}
	if !strings.Contains(msg.HTML, `<h2 class="section l1">Tech</h2>`) || !strings.Contains(msg.HTML, `<h3 class="section l2">Go</h3>`) {
		t.Errorf("html should nest headings:\n%s", msg.HTML)
	}
}

func TestBuildFilters(t *testing.T) {
	ctx := context.Background()
	st, _ := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.SetFeedMaxPerSource(ctx, feed.ID, 2)
	feed, _ = st.GetFeedByID(ctx, feed.ID)
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://tube", Title: "Tube"})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://shorts-fan", Title: "Fan"})
	srcs, _ := st.ListSources(ctx, feed.ID)
	now := time.Now()
	for _, src := range srcs {
		st.UpsertItems(ctx, src.ID, []store.NewItem{
			{GUID: "1", Title: "short 1", Link: "https://www.youtube.com/shorts/a", PublishedAt: now},
			{GUID: "2", Title: "short 2", Link: "https://www.youtube.com/shorts/b", PublishedAt: now.Add(-time.Minute)},
			{GUID: "3", Title: "video", Link: "https://www.youtube.com/watch?v=c", PublishedAt: now.Add(-2 * time.Minute)},
		})
	}
	filters, _ := st.ListFilters(ctx)
	shorts := filters[0]
	shorts.Enabled = true
	st.SaveFilter(ctx, shorts)
	// One source wants its Shorts anyway.
	st.SetSourceChoices(ctx, srcs[1].ID, store.Choices{shorts.ID: false})

	d, err := Build(ctx, st, feed, store.Period{Start: now.Add(-72 * time.Hour), End: now}, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range d.Body.Sources {
		for _, e := range g.Entries {
			got = append(got, g.Source+":"+e.Title)
		}
	}
	// Filtering happens before the cap of 2, so Tube still gets its video.
	if want := "Tube:video,Fan:short 1,Fan:short 2"; strings.Join(got, ",") != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if d.Hidden != 2 || d.Count() != 3 {
		t.Errorf("hidden %d, items %d", d.Hidden, d.Count())
	}
	if msg, _ := d.Render(); !strings.Contains(msg.Text, "3 stories · 2 hidden by filters") || !strings.Contains(msg.HTML, "2 hidden by filters") {
		t.Errorf("footer should count hidden stories:\n%s", msg.Text)
	}
}

func TestBlocks(t *testing.T) {
	at := func(s string) time.Time {
		t, err := time.Parse("2006-01-02 15:04:05", s)
		if err != nil {
			panic(err)
		}
		return t
	}
	daily := store.Feed{Schedule: "0 6 * * *", Timezone: "UTC"}
	for _, tt := range []struct {
		name, now, wantStart, wantEnd string // wantEnd is the block's
	}{
		{"early, by hand", "2026-10-22 05:00:00", "2026-10-21 06:00:00", "2026-10-22 06:00:00"},
		{"just after a run", "2026-10-22 06:00:01", "2026-10-22 06:00:00", "2026-10-23 06:00:00"},
	} {
		now := at(tt.now)
		p, end := Current(daily, now)
		if !p.Start.Equal(at(tt.wantStart)) || !p.End.Equal(now) || !end.Equal(at(tt.wantEnd)) {
			t.Errorf("%s: period %v – %v in block to %v, want from %s in block to %s", tt.name, p.Start, p.End, end, tt.wantStart, tt.wantEnd)
		}
	}

	if p := Block(daily, at("2026-10-22 06:00:00")); !p.Start.Equal(at("2026-10-21 06:00:00")) || !p.End.Equal(at("2026-10-22 06:00:00")) {
		t.Errorf("block = %+v", p)
	}
	due := func(after, now string, max int) string {
		var out []string
		for _, end := range DueBlocks(daily, at(after), at(now), max) {
			out = append(out, end.Format("Jan 2"))
		}
		return strings.Join(out, ",")
	}
	if got := due("2026-10-19 06:00:00", "2026-10-22 06:00:05", 50); got != "Oct 20,Oct 21,Oct 22" {
		t.Errorf("due after three days off: %s", got)
	}
	if got := due("2026-10-19 06:00:00", "2026-10-22 06:00:05", 2); got != "Oct 21,Oct 22" {
		t.Errorf("due, capped, keeps the latest: %s", got)
	}
	if got := due("2026-10-22 06:00:00", "2026-10-22 23:00:00", 50); got != "" {
		t.Errorf("nothing due before the next run: %s", got)
	}
}

func TestCopiedSourceBacklog(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *", "UTC")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a/feed", Title: "A"})
	srcs, _ := st.ListSources(ctx, feed.ID)

	// A source just added to the feed brings stories from days ago, which
	// an edition only shows if they're in its period.
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	var items []store.NewItem
	for i := range 5 {
		items = append(items, store.NewItem{GUID: fmt.Sprint(i), Title: fmt.Sprint("story ", i),
			PublishedAt: now.Add(-time.Duration(i) * 24 * time.Hour)})
	}
	st.UpsertItems(ctx, srcs[0].ID, items)
	d, err := Build(ctx, st, feed, Block(feed, time.Date(2026, 10, 23, 6, 0, 0, 0, time.UTC)), time.Date(2026, 10, 23, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 1 || d.Body.Sources[0].Entries[0].Title != "story 0" {
		t.Errorf("want only today's story, got %+v", d.Body.Sources)
	}
}

func TestPreview(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *", "UTC")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a/feed", Title: "A"})
	srcs, _ := st.ListSources(ctx, feed.ID)
	thu := time.Date(2026, 10, 22, 16, 0, 0, 0, time.UTC)
	fri := time.Date(2026, 10, 23, 6, 0, 0, 0, time.UTC)
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "1", Title: "so far", PublishedAt: thu.Add(-time.Hour)}})

	// Published Thursday afternoon, it's a preview of Friday's edition.
	p, end := Current(feed, thu)
	d, err := Build(ctx, st, feed, p, end)
	if err != nil {
		t.Fatal(err)
	}
	if !end.Equal(fri) || d.Date != "Friday, 23 October 2026 · Preview" || !strings.Contains(d.Subject(), "Preview") {
		t.Errorf("preview dated %q, block %v", d.Date, end)
	}
	if !d.Created.Equal(thu) {
		t.Errorf("a preview is made when it's published: %v", d.Created)
	}
	// The full edition has every story of the block, the preview's too.
	if d, _ := Build(ctx, st, feed, Block(feed, fri), fri); d.Date != "Friday, 23 October 2026" || d.Count() != 1 {
		t.Errorf("full edition %q with %d stories", d.Date, d.Count())
	}
}
