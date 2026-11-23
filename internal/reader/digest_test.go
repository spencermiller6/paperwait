package reader

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"paperwait/internal/builder"
	"paperwait/internal/store"
)

func TestBuildAndRender(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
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

	// A source's own number caps it; the global number caps the section.
	count := func() []int {
		feed, _ = st.GetFeedByID(ctx, feed.ID)
		d, err := Build(ctx, st, feed, now)
		if err != nil {
			t.Fatal(err)
		}
		var n []int
		for _, g := range allGroups(d) {
			n = append(n, len(g.Entries))
		}
		return n
	}
	if got := count(); fmt.Sprint(got) != "[15 2]" {
		t.Errorf("every story: %v", got)
	}
	// The newest 10 of the section's 17: Chatty's two and Wire's newest 8.
	st.SaveSettings(ctx, store.Settings{MaxPerSection: 10})
	if got := count(); fmt.Sprint(got) != "[8 2]" {
		t.Errorf("section limit: %v", got)
	}

	d, err := Build(ctx, st, feed, now)
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 10 {
		t.Fatalf("want 10 items, got %d", d.Count())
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
	// The email is a whole page with its own styles, and no footer; the
	// content alone is for showing inside another page.
	if !strings.HasPrefix(msg.HTML, "<!doctype html>") || !strings.Contains(msg.HTML, "<style>") ||
		strings.Contains(msg.HTML, "10 stories") || strings.Contains(msg.Text, "10 stories") {
		t.Errorf("email:\n%s\n%s", msg.HTML, msg.Text)
	}
	content, err := d.Content()
	if err != nil || strings.Contains(string(content), "<html") || strings.Contains(string(content), "<style") ||
		!strings.Contains(string(content), `<div class="masthead">`) || !strings.Contains(msg.HTML, string(content)) {
		t.Errorf("content: %v\n%s", err, content)
	}
}

func TestBuildEmpty(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	d, err := Build(ctx, st, feed, time.Now())
	if err != nil || d.Count() != 0 {
		t.Fatalf("count=%d err=%v", d.Count(), err)
	}
	// An empty edition says so.
	msg, err := d.Render()
	if err != nil || !strings.Contains(msg.HTML, "Nothing came in for this edition.") || !strings.Contains(msg.Text, "Nothing came in") {
		t.Errorf("empty edition: %v\n%s\n%s", err, msg.HTML, msg.Text)
	}
}

func TestBuildNestsSections(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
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

	d, err := Build(ctx, st, feed, now)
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
	want := []string{"#General", "Top", "#News", "Wire", "#Tech", "##Go", "Go Blog"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %q, want %q", got, want)
	}

	msg, _ := d.Render()
	if !strings.Contains(msg.Text, "# Tech\n\n## Go\n\n== GO BLOG ==") {
		t.Errorf("text should nest headings:\n%s", msg.Text)
	}
	if !regexp.MustCompile(`<h2 class="section l1" id="section-\d+" data-toc="1">Tech</h2>`).MatchString(msg.HTML) ||
		!regexp.MustCompile(`<h3 class="section l2" id="section-\d+" data-toc="2">Go</h3>`).MatchString(msg.HTML) {
		t.Errorf("html should nest headings:\n%s", msg.HTML)
	}
}

func TestSectionCapsCountSeparately(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	st.SaveSettings(ctx, store.Settings{MaxPerSection: 2})
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	secs, _ := st.ListSections(ctx, feed.ID)
	inner, _ := st.CreateSection(ctx, feed.ID, secs[0].ID, "Inner")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://outer", Title: "Outer"})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://inner", Title: "In", SectionID: inner.ID})
	srcs, _ := st.ListSources(ctx, feed.ID)
	now := time.Now()
	for _, src := range srcs {
		st.UpsertItems(ctx, src.ID, []store.NewItem{
			{GUID: "1", Title: "1", PublishedAt: now},
			{GUID: "2", Title: "2", PublishedAt: now.Add(-time.Minute)},
			{GUID: "3", Title: "3", PublishedAt: now.Add(-2 * time.Minute)},
		})
	}
	d, err := Build(ctx, st, feed, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range allGroups(d) {
		got = append(got, fmt.Sprintf("%s:%d", g.Source, len(g.Entries)))
	}
	if want := "Outer:2,In:2"; strings.Join(got, ",") != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestBuildPart(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	st.SaveSettings(ctx, store.Settings{MaxPerSection: 1})
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	secs, _ := st.ListSections(ctx, feed.ID)
	inner, _ := st.CreateSection(ctx, feed.ID, secs[0].ID, "Inner")
	other, _ := st.CreateSection(ctx, feed.ID, 0, "Other")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a", Title: "A", MaxPerSource: 1})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://b", Title: "B", SectionID: inner.ID})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://c", Title: "C", SectionID: other.ID})
	srcs, _ := st.ListSources(ctx, feed.ID)
	now := time.Now()
	for _, src := range srcs {
		st.UpsertItems(ctx, src.ID, []store.NewItem{
			{GUID: "1", Title: "1", PublishedAt: now},
			{GUID: "2", Title: "2", PublishedAt: now.Add(-time.Minute)},
		})
	}
	groups := func(part Part) string {
		d, err := BuildPart(ctx, st, feed, now, part)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, g := range allGroups(d) {
			got = append(got, fmt.Sprintf("%s:%d", g.Source, len(g.Entries)))
		}
		return d.Part + " " + strings.Join(got, ",")
	}
	// No caps, a source's own included; a section has the ones inside it.
	if got := groups(Part{SectionID: secs[0].ID}); got != "General A:2,B:2" {
		t.Errorf("section: %q", got)
	}
	if got := groups(Part{SourceID: srcs[0].ID}); got != "A A:2" {
		t.Errorf("source: %q", got)
	}
	for _, part := range []Part{{SectionID: 999}, {SourceID: 999}} {
		if _, err := BuildPart(ctx, st, feed, now, part); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%+v: %v", part, err)
		}
	}
}

func TestNearest(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "0 6 * * *", "UTC")
	other, _ := st.CreateSection(ctx, feed.ID, 0, "Other")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a", Title: "A"})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://b", Title: "B", SectionID: other.ID})
	srcs, _ := st.ListSources(ctx, feed.ID)
	day := 24 * time.Hour
	end := time.Date(2026, 10, 20, 6, 0, 0, 0, time.UTC)
	story := func(src store.Source, guid, title string, back time.Duration) {
		st.UpsertItems(ctx, src.ID, []store.NewItem{{GUID: guid, Title: title, Link: "http://x/" + guid, PublishedAt: end.Add(-back)}})
	}
	story(srcs[0], "1", "a", 3*day+time.Hour)  // the block ending 3 days back
	story(srcs[1], "2", "b", 2*day+time.Hour)  // 2 days back
	story(srcs[0], "3", "a", -5*day+time.Hour) // 5 days on
	story(srcs[1], "4", "b", 400*day)          // over a year back
	filters, _ := st.ListFilters(ctx)
	shorts := filters[0]
	shorts.Enabled = true
	st.SaveFilter(ctx, shorts)
	st.UpsertItems(ctx, srcs[1].ID, []store.NewItem{{GUID: "5", Title: "short", Link: "https://www.youtube.com/shorts/x", PublishedAt: end.Add(-day - time.Hour)}})

	near := func(part Part, older bool) string {
		at, err := Nearest(ctx, st, feed, end, part, older)
		if err != nil {
			t.Fatal(err)
		}
		if at.IsZero() {
			return "none"
		}
		return fmt.Sprint(int(end.Sub(at) / day))
	}
	for _, tt := range []struct {
		part         Part
		older, newer string
	}{
		{Part{}, "2", "-5"},
		{Part{SourceID: srcs[0].ID}, "3", "-5"},
		// B's Short, a day back, is filtered out; its story over a year back is too far.
		{Part{SourceID: srcs[1].ID}, "2", "none"},
		{Part{SectionID: other.ID}, "2", "none"},
	} {
		if got := near(tt.part, true) + " " + near(tt.part, false); got != tt.older+" "+tt.newer {
			t.Errorf("%+v: got %s, want %s %s", tt.part, got, tt.older, tt.newer)
		}
	}
	if _, err := Nearest(ctx, st, feed, end, Part{SourceID: 999}, true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing source: %v", err)
	}
}

func TestBuildFilters(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://tube", Title: "Tube", MaxPerSource: 2})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://shorts-fan", Title: "Fan", MaxPerSource: 2})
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

	d, err := Build(ctx, st, feed, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range allGroups(d) {
		for _, e := range g.Entries {
			got = append(got, g.Source+":"+e.Title)
		}
	}
	// Filtering happens before the cap of 2, so Tube still gets its video.
	if want := "Tube:video,Fan:short 1,Fan:short 2"; strings.Join(got, ",") != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if d.Count() != 3 {
		t.Errorf("items %d, want 3", d.Count())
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
	if p := builder.Block(daily, at("2026-10-22 06:00:00")); !p.Start.Equal(at("2026-10-21 06:00:00")) || !p.End.Equal(at("2026-10-22 06:00:00")) {
		t.Errorf("block = %+v", p)
	}
}

func TestCopiedSourceBacklog(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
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
	d, err := Build(ctx, st, feed, time.Date(2026, 10, 23, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 1 || allGroups(d)[0].Entries[0].Title != "story 0" {
		t.Errorf("want only today's story, got %+v", allGroups(d))
	}
}

// allGroups is every source's group in d, wherever its section.
func allGroups(d *Digest) []SourceGroup {
	var out []SourceGroup
	var walk func(s Section)
	walk = func(s Section) {
		out = append(out, s.Sources...)
		for _, c := range s.Sections {
			walk(c)
		}
	}
	walk(d.Body)
	return out
}
