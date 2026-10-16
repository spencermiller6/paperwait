package opml

import (
	"strings"
	"testing"
)

func TestParseNestedAndCase(t *testing.T) {
	src := `<?xml version="1.0"?><opml><body>
	  <outline text="Folder"><outline text="A" xmlUrl="http://a/feed"/></outline>
	  <outline title="B" text="ignored" xmlurl="http://b/feed"/>
	</body></opml>`
	subs, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 2 || subs[0] != (Subscription{"A", "http://a/feed"}) || subs[1] != (Subscription{"B", "http://b/feed"}) {
		t.Errorf("got %+v", subs)
	}
}
