package opml

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseNestedAndCase(t *testing.T) {
	src := `<?xml version="1.0"?><opml><body>
	  <outline text="Folder"><outline text="A" xmlUrl="http://a/feed" htmlUrl="http://a/"/>
	    <outline text="Inner"><outline text="C" xmlUrl="http://c/feed"/></outline></outline>
	  <outline title="B" text="ignored" xmlurl="http://b/feed"/>
	</body></opml>`
	subs, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []Subscription{
		{Title: "A", URL: "http://a/feed", SiteURL: "http://a/", Folder: "Folder"},
		{Title: "C", URL: "http://c/feed", Folder: "Folder / Inner"},
		{Title: "B", URL: "http://b/feed"},
	}
	if !reflect.DeepEqual(subs, want) {
		t.Errorf("got  %+v\nwant %+v", subs, want)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	subs := []Subscription{
		{Title: "A & Co", URL: "http://a/feed?x=1&y=2", SiteURL: "http://a/", Folder: "News"},
		{Title: "Top", URL: "http://top/feed"},
		{Title: "C", URL: "http://c/feed", Folder: "News / Local"},
		{Title: "B", URL: "http://b/feed", Folder: "News"},
		{URL: "http://untitled/feed", Folder: "Tech"},
	}
	var buf bytes.Buffer
	if err := Write(&buf, "My <feed>", subs, time.Date(2026, 10, 16, 6, 0, 0, 0, time.UTC)); err != nil {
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
	// Folders group their members, in order of first appearance; untitled
	// sources are written with their URL as the name.
	want := []Subscription{
		{Title: "A & Co", URL: "http://a/feed?x=1&y=2", SiteURL: "http://a/", Folder: "News"},
		{Title: "C", URL: "http://c/feed", Folder: "News / Local"},
		{Title: "B", URL: "http://b/feed", Folder: "News"},
		{Title: "Top", URL: "http://top/feed"},
		{Title: "http://untitled/feed", URL: "http://untitled/feed", Folder: "Tech"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip:\ngot  %+v\nwant %+v", got, want)
	}
}
