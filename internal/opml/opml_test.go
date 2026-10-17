package opml

import (
	"bytes"
	"context"
	"path/filepath"
	"reflect"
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
	got, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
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
	if err := Write(&buf, "My <feed>", root, time.Date(2026, 10, 16, 6, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{`<?xml version="1.0" encoding="UTF-8"?>`, `<opml version="2.0">`,
		`<title>My &lt;feed&gt;</title>`, `xmlUrl="http://a/feed?x=1&amp;y=2"`, `type="rss"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output should contain %q:\n%s", want, out)
		}
	}

	got, err := Parse(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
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
	added, err := Import(ctx, st, f.ID, root)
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
	tree := FromOutline(store.BuildOutline(secs, srcs))
	if tree.Count() != 3 || len(tree.Folders) != 2 || tree.Folders[0].Folders[0].Title != "Local" || tree.Folders[1].Title != "Empty" {
		t.Errorf("export tree %+v", tree)
	}
}
