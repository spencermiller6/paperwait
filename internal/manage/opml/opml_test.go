package opml

import (
	"bytes"
	"context"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"myfeed/internal/store"
)

func TestParseNestedAndCase(t *testing.T) {
	src := `<?xml version="1.0"?><opml><body>
	  <outline text="Folder"><outline text="A" xmlUrl="http://a/feed" htmlUrl="http://a/"/>
	    <outline text="Inner"><outline text="C" xmlUrl="http://c/feed"/></outline>
	    <outline text="Empty"/></outline>
	  <outline title="B" text="ignored" xmlurl="http://b/feed"/>
	  <outline><outline text="D" xmlUrl="http://d/feed"/></outline>
	</body></opml>`
	doc, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	got := doc.Body
	want := Folder{
		Subs: []Subscription{{Title: "B", URL: "http://b/feed"}, {Title: "D", URL: "http://d/feed"}},
		Folders: []Folder{{
			Title: "Folder",
			Subs:  []Subscription{{Title: "A", URL: "http://a/feed", SiteURL: "http://a/"}},
			Folders: []Folder{
				{Title: "Inner", Subs: []Subscription{{Title: "C", URL: "http://c/feed"}}},
				{Title: "Empty"},
			},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if got.Count() != 4 {
		t.Errorf("Count = %d, want 4", got.Count())
	}
}

func TestWriteRoundTrip(t *testing.T) {
	root := Folder{
		Subs: []Subscription{{Title: "Top", URL: "http://top/feed"}},
		Folders: []Folder{
			{Title: "News", Subs: []Subscription{
				{Title: "A & Co", URL: "http://a/feed?x=1&y=2", SiteURL: "http://a/"},
				{Title: "B", URL: "http://b/feed"},
			}, Folders: []Folder{{Title: "Local / Regional", Subs: []Subscription{{Title: "C", URL: "http://c/feed"}}}}},
			{Title: "Tech", Subs: []Subscription{{URL: "http://untitled/feed"}}},
			{Title: "Empty"},
		},
	}
	var buf bytes.Buffer
	if err := Write(&buf, Document{Title: "My <feed>", Body: root}, time.Date(2026, 10, 16, 6, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{`<?xml version="1.0" encoding="UTF-8"?>`, `<opml version="2.0" xmlns:myfeed="` + Namespace + `">`,
		`<title>My &lt;feed&gt;</title>`, `xmlUrl="http://a/feed?x=1&amp;y=2"`, `type="rss"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output should contain %q:\n%s", want, out)
		}
	}
	// Settings that aren't set aren't written.
	if strings.Contains(out, "myfeed:maxPerSource") {
		t.Errorf("unset settings were written:\n%s", out)
	}

	doc, err := Parse(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	got := doc.Body
	if doc.Title != "My <feed>" {
		t.Errorf("title %q", doc.Title)
	}
	// Untitled sources are written with their URL as the name.
	root.Folders[1].Subs[0].Title = "http://untitled/feed"
	if !reflect.DeepEqual(got, root) {
		t.Errorf("round trip:\ngot  %+v\nwant %+v", got, root)
	}
}

func TestImportCreatesSections(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a/feed"})

	root := Folder{
		Subs: []Subscription{{Title: "A", URL: "http://a/feed"}}, // already present
		Folders: []Folder{
			{Title: "news", Subs: []Subscription{{Title: "B", URL: "http://b/feed"}},
				Folders: []Folder{{Title: "Local", Subs: []Subscription{{URL: "http://c/feed"}}}}},
			{Title: "Empty"},
		},
	}
	added, err := Import(ctx, st, f, Document{Body: root})
	if err != nil || added != 2 {
		t.Fatalf("added %d, err %v", added, err)
	}
	srcs, _ := st.ListSources(ctx, f.ID)
	var got []string
	for _, s := range srcs {
		got = append(got, s.URL+"@"+s.SectionName())
	}
	// "news" joins the existing News section.
	if want := []string{"http://a/feed@", "http://b/feed@News", "http://c/feed@News / Local"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if srcs[1].SectionID != news.ID {
		t.Errorf("b should be in the existing News section")
	}
	if secs, _ := st.ListSections(ctx, f.ID); len(secs) != 3 {
		t.Errorf("want News, Local and Empty, got %+v", secs)
	}

	// Export gives the same tree back.
	secs, _ := st.ListSections(ctx, f.ID)
	tree := FromFeed(f, store.BuildOutline(secs, srcs), nil).Body
	if tree.Count() != 3 || len(tree.Folders) != 2 || tree.Folders[0].Folders[0].Title != "Local" || tree.Folders[1].Title != "Empty" {
		t.Errorf("export tree %+v", tree)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.SetFeedMaxPerSource(ctx, f.ID, 5)
	f, _ = st.GetFeedByID(ctx, f.ID)
	fields, _ := st.ListFields(ctx)
	author := fields[0]
	day, _ := st.CreateField(ctx, "Release day", store.FillNone)
	st.CreateField(ctx, "Unused", store.FillNone)
	fields, _ = st.ListFields(ctx)
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a/feed", MaxPerSource: 2,
		Values: map[int64]string{author.ID: "Ann", day.ID: "Friday"}})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://b/feed"})
	srcs, _ := st.ListSources(ctx, f.ID)
	st.RecordFetch(ctx, srcs[1].ID, "", "Reported", "", nil)
	srcs, _ = st.ListSources(ctx, f.ID)

	var buf bytes.Buffer
	if err := Write(&buf, FromFeed(f, store.BuildOutline(nil, srcs), fields), time.Now()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	// The namespace is declared once, and each setting uses its prefix.
	for _, want := range []string{`<opml version="2.0" xmlns:myfeed="` + Namespace + `">`,
		`<myfeed:maxPerSource>5</myfeed:maxPerSource>`, `<myfeed:field name="Release day" attr="release-day">`,
		`xmlUrl="http://a/feed" myfeed:author="Ann" myfeed:release-day="Friday" myfeed:maxPerSource="2"`,
		// Like titles, a field shows what the feed reports when there's no value of the source's own.
		`xmlUrl="http://b/feed" myfeed:author="Reported">`} {
		if !strings.Contains(out, want) {
			t.Errorf("output should contain %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "xmlns") != 1 || strings.Count(out, "maxPerSource") != 3 {
		t.Errorf("unexpected namespace use:\n%s", out)
	}

	doc, err := Parse(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if doc.MaxPerSource != 5 || doc.Body.Subs[0].MaxPerSource != 2 || doc.Body.Subs[1].MaxPerSource != 0 ||
		!slices.Equal(doc.Fields, []string{"Author", "Release day", "Unused"}) ||
		!maps.Equal(doc.Body.Subs[0].Fields, map[string]string{"Author": "Ann", "Release day": "Friday"}) {
		t.Errorf("parsed %+v", doc)
	}

	// Importing gives a new feed the file's settings, but never overrides a
	// feed's own.
	g, _ := st.CreateFeed(ctx, "G", "", "UTC")
	if _, err := Import(ctx, st, g, doc); err != nil {
		t.Fatal(err)
	}
	g, _ = st.GetFeedByID(ctx, g.ID)
	gs, _ := st.ListSources(ctx, g.ID)
	if g.MaxPerSource != 5 || gs[0].MaxPerSource != 2 || gs[1].MaxPerSource != 0 ||
		gs[0].Values[author.ID] != "Ann" || gs[0].Values[day.ID] != "Friday" {
		t.Errorf("imported: feed %d, sources %+v", g.MaxPerSource, gs)
	}
	st.SetFeedMaxPerSource(ctx, g.ID, 3)
	g, _ = st.GetFeedByID(ctx, g.ID)
	Import(ctx, st, g, doc)
	if g, _ = st.GetFeedByID(ctx, g.ID); g.MaxPerSource != 3 {
		t.Errorf("import overrode the feed's own setting: %d", g.MaxPerSource)
	}

	// Another program's prefix for the same namespace is understood too.
	other := `<opml xmlns:x="` + Namespace + `"><head><x:maxPerSource>4</x:maxPerSource></head>
		<body><outline text="A" xmlUrl="http://a" x:maxPerSource="1" maxPerSource="9" x:author="Bo"/></body></opml>`
	if doc, err := Parse(strings.NewReader(other)); err != nil || doc.MaxPerSource != 4 || doc.Body.Subs[0].MaxPerSource != 1 ||
		doc.Body.Subs[0].Fields["author"] != "Bo" {
		t.Errorf("other prefix: %+v %v", doc, err)
	}
}
