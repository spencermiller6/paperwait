package reader

import (
	"context"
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

	feed, _ := st.CreateFeed(ctx, "Morning <Post>", "")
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

	// A source's own number caps it.
	count := func() []int {
		feed, _ = st.GetFeedByID(ctx, feed.ID)
		d, err := Build(ctx, st, feed, now)
		if err != nil {
			t.Fatal(err)
		}
		n := map[string]int{}
		for _, e := range allEntries(d) {
			n[e.Source]++
		}
		return []int{n["Wire"], n["Chatty"]}
	}
	if got := count(); fmt.Sprint(got) != "[15 2]" {
		t.Errorf("every story: %v", got)
	}

	d, err := Build(ctx, st, feed, now)
	if err != nil {
		t.Fatal(err)
	}
	if d.Count() != 17 {
		t.Fatalf("want 17 items, got %d", d.Count())
	}

	msg, err := d.Render()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.HTML, "<script>alert") || strings.Contains(msg.HTML, "Morning <Post>") {
		t.Error("HTML output is not escaped")
	}
	// Each story's meta line starts with its source.
	if !strings.Contains(msg.Text, "\n  Wire · ") || !strings.Contains(msg.HTML, `<p class="meta">Chatty · `) ||
		strings.Contains(msg.HTML, `class="source"`) || !strings.Contains(msg.Subject, "Morning <Post>") {
		t.Errorf("unexpected text/subject: %q / %q", msg.Text, msg.Subject)
	}
	// The email is a whole page with its own styles, and no footer; the
	// content alone is for showing inside another page.
	if !strings.HasPrefix(msg.HTML, "<!doctype html>") || !strings.Contains(msg.HTML, "<style>") ||
		strings.Contains(msg.HTML, "17 stories") || strings.Contains(msg.Text, "17 stories") {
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
	feed, _ := st.CreateFeed(ctx, "F", "")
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

func TestBuildSections(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "")
	tech, _ := st.CreateSection(ctx, feed.ID, "Tech")
	news, _ := st.CreateSection(ctx, feed.ID, "News")
	st.CreateSection(ctx, feed.ID, "Empty")
	st.MoveSection(ctx, feed.ID, news.ID, true)
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://go", Title: "Go Blog", SectionID: tech.ID})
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
	for _, sec := range d.Sections {
		got = append(got, "#"+sec.Name)
		for _, e := range sec.Entries {
			got = append(got, e.Source)
		}
	}
	// Sections come in order, and ones with nothing new (Empty, Quiet) are left out.
	want := []string{"#General", "Top", "#News", "Wire", "#Tech", "Go Blog"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %q, want %q", got, want)
	}

	msg, _ := d.Render()
	if !strings.Contains(msg.Text, "# Tech\n\n* Go Blog story\n  Go Blog · ") {
		t.Errorf("text should head each section:\n%s", msg.Text)
	}
	// Each section is a <section> of its own, so the web edition can keep its heading in view.
	if !regexp.MustCompile(`<section id="section-\d+" data-toc>\s*<h2 class="section">Tech</h2>[\s\S]*?</section>`).MatchString(msg.HTML) {
		t.Errorf("html should head each section:\n%s", msg.HTML)
	}
}

func TestNearest(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "0 6 * * *")
	other, _ := st.CreateSection(ctx, feed.ID, "Other")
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

	near := func(older bool) string {
		at, err := Nearest(ctx, st, feed, end, older)
		if err != nil {
			t.Fatal(err)
		}
		if at.IsZero() {
			return "none"
		}
		return fmt.Sprint(int(end.Sub(at) / day))
	}
	// B's Short, a day back, is filtered out, so the older is 2 days back.
	if got := near(true) + " " + near(false); got != "2 -5" {
		t.Errorf("got %s, want 2 -5", got)
	}

	// Further away, it's found all the same, up to a year either side.
	far, _ := st.CreateFeed(ctx, "Far", "0 6 * * *")
	st.AddSource(ctx, far.ID, store.SourceFields{URL: "http://far", Title: "Far"})
	farSrcs, _ := st.ListSources(ctx, far.ID)
	for i, back := range []time.Duration{100 * day, 101 * day, -200 * day, -199 * day} {
		st.UpsertItems(ctx, farSrcs[0].ID, []store.NewItem{{GUID: fmt.Sprint(i), Title: "far", Link: "http://far/" + fmt.Sprint(i),
			PublishedAt: end.Add(-back - time.Hour)}})
	}
	for _, tt := range []struct {
		older bool
		want  time.Duration
	}{{true, 100 * day}, {false, -199 * day}} {
		if at, err := Nearest(ctx, st, far, end, tt.older); err != nil || !at.Equal(end.Add(-tt.want)) {
			t.Errorf("older=%v: got %v, want %v (err %v)", tt.older, at, end.Add(-tt.want), err)
		}
	}
}

// Latest is the newest edition with a story in it, by now, looking back up
// to a year.
func TestLatest(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "0 6 * * *")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a", Title: "A"})
	srcs, _ := st.ListSources(ctx, feed.ID)
	day := 24 * time.Hour
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	last := time.Date(2026, 10, 20, 6, 0, 0, 0, time.UTC)
	latest := func() time.Time {
		at, err := Latest(ctx, st, feed, now)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	if at := latest(); !at.IsZero() {
		t.Errorf("with no stories: %v", at)
	}
	add := func(guid string, at time.Time) {
		st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: guid, Title: guid, Link: "http://a/" + guid, PublishedAt: at}})
	}
	add("year", last.Add(-370*day))
	if at := latest(); !at.IsZero() {
		t.Errorf("with none in the past year: %v", at)
	}
	add("old", last.Add(-3*day-time.Hour))
	add("unfinished", now.Add(-time.Hour)) // in the block that hasn't ended yet
	if at := latest(); !at.Equal(last.Add(-3 * day)) {
		t.Errorf("with the latest empty: %v", at)
	}
	add("last", last)
	if at := latest(); !at.Equal(last) {
		t.Errorf("with a story at the end of the latest: %v", at)
	}
}

func TestBuildFilters(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "")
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
	for _, e := range allEntries(d) {
		got = append(got, e.Source+":"+e.Title)
	}
	// Filtering happens before the cap of 2, so Tube still gets its video.
	if want := "Tube:video,Fan:short 1,Fan:short 2"; strings.Join(got, ",") != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if d.Count() != 3 {
		t.Errorf("items %d, want 3", d.Count())
	}
}

func TestBuildPrefers(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a", Title: "A", MaxPerSource: 2})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://b", Title: "B", MaxPerSource: 2})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://c", Title: "C"})
	srcs, _ := st.ListSources(ctx, feed.ID)
	now := time.Now()
	for _, src := range srcs {
		st.UpsertItems(ctx, src.ID, []store.NewItem{
			{GUID: "1", Title: "news", PublishedAt: now},
			{GUID: "2", Title: "go 1", PublishedAt: now.Add(-time.Minute)},
			{GUID: "3", Title: "more news", PublishedAt: now.Add(-2 * time.Minute)},
			{GUID: "4", Title: "go 2", PublishedAt: now.Add(-3 * time.Minute)},
			{GUID: "5", Title: "go 3", PublishedAt: now.Add(-4 * time.Minute)},
		})
	}
	goFirst, _ := st.SaveFilter(ctx, store.Filter{Name: "Go first", Action: store.Prefer, Field: store.FieldTitle,
		Match: store.MatchContains, Pattern: "go", Enabled: true})
	// B doesn't want it.
	st.SetSourceChoices(ctx, srcs[1].ID, store.Choices{goFirst.ID: false})

	build := func() string {
		d, err := Build(ctx, st, feed, now)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range allEntries(d) {
			got = append(got, e.Source+":"+e.Title)
		}
		return strings.Join(got, ",")
	}
	// A keeps its two newest Go stories, still newest first; B its two
	// newest stories; C has no cap, so every story shows.
	want := "A:go 1,A:go 2,B:news,B:go 1,C:news,C:go 1,C:more news,C:go 2,C:go 3"
	if got := build(); got != want {
		t.Errorf("source caps:\ngot  %s\nwant %s", got, want)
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
	daily := store.Feed{Schedule: "0 6 * * *"}
	if p := builder.Block(daily, "UTC", at("2026-10-22 06:00:00")); !p.Start.Equal(at("2026-10-21 06:00:00")) || !p.End.Equal(at("2026-10-22 06:00:00")) {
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
	feed, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *")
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
	if d.Count() != 1 || allEntries(d)[0].Title != "story 0" {
		t.Errorf("want only today's story, got %+v", allEntries(d))
	}
}

// allEntries is every story in d, wherever its section.
func allEntries(d *Digest) []Entry {
	var out []Entry
	for _, sec := range d.Sections {
		out = append(out, sec.Entries...)
	}
	return out
}

func TestStoryOrder(t *testing.T) {
	ctx := context.Background()
	st, _ := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	defer st.Close()
	feed, _ := st.CreateFeed(ctx, "F", "")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a", Title: "A"})
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://b", Title: "B"})
	srcs, _ := st.ListSources(ctx, feed.ID)
	now := time.Now()
	for i, src := range srcs {
		back := time.Duration(i) * time.Minute // B's stories are a minute older than A's
		st.UpsertItems(ctx, src.ID, []store.NewItem{
			{GUID: "1", Title: "1", PublishedAt: now.Add(-back)},
			{GUID: "2", Title: "go 2", PublishedAt: now.Add(-2*time.Minute - back)},
		})
	}
	st.SaveFilter(ctx, store.Filter{Name: "Go", Action: store.Prefer, Field: store.FieldTitle,
		Match: store.MatchContains, Pattern: "go", Enabled: true})

	build := func(order ...string) string {
		set, _ := st.GetSettings(ctx)
		if order != nil {
			set.StoryOrder, _ = store.ParseStoryOrder(order)
			st.SaveSettings(ctx, set)
		}
		d, err := Build(ctx, st, feed, now)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range allEntries(d) {
			got = append(got, e.Source+":"+e.Title)
		}
		return strings.Join(got, ",")
	}
	for _, tt := range []struct {
		order []string
		want  string
	}{
		// By default, each source's stories in turn, newest first.
		{nil, "A:1,A:go 2,B:1,B:go 2"},
		// By date alone, the sources' stories mix.
		{[]string{"newest", "-source", "-prefer"}, "A:1,B:1,A:go 2,B:go 2"},
		// Preferred stories first, then oldest first; a key that's off
		// changes nothing wherever it is.
		{[]string{"prefer", "-source", "oldest"}, "B:go 2,A:go 2,B:1,A:1"},
		// With every key off, stories stay as they are by default.
		{[]string{"-prefer", "-oldest", "-source"}, "A:1,A:go 2,B:1,B:go 2"},
	} {
		if got := build(tt.order...); got != tt.want {
			t.Errorf("%v: got %q, want %q", tt.order, got, tt.want)
		}
	}
}
