package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAddWithoutFeeds(t *testing.T) {
	s, _ := newServer(t)
	r := get(t, s.Handler(), "/add?url=https://example.com/")
	if r.code != http.StatusOK || !strings.Contains(r.body, `href="/feeds/new"`) || strings.Contains(r.body, `<select`) {
		t.Fatalf("got %d, want a link to make a feed and no form", r.code)
	}
}

func TestAddPage(t *testing.T) {
	s, st := newServer(t)
	ctx := context.Background()
	f, err := st.CreateFeed(ctx, "Morning", "0 6 * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	tech, err := st.CreateSection(ctx, f.ID, 0, "Tech")
	if err != nil {
		t.Fatal(err)
	}
	place := fmt.Sprintf("%d:%d", f.ID, tech.ID)

	r := get(t, s.Handler(), "/add?"+url.Values{"url": {"https://example.com/blog"}, "title": {"Example Blog"}}.Encode())
	for _, want := range []string{`value="https://example.com/blog"`, `value="Example Blog"`, `<option value="` + place + `">Morning / Tech</option>`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("add page lacks %s", want)
		}
	}

	// Apps that share the link inside text.
	r = get(t, s.Handler(), "/add?"+url.Values{"text": {"Look at this https://example.com/post?id=1 today"}}.Encode())
	if !strings.Contains(r.body, `value="https://example.com/post?id=1"`) {
		t.Error("the link in shared text isn't filled in")
	}
	if r = get(t, s.Handler(), "/add"); r.code != http.StatusOK || !strings.Contains(r.body, `name="url" value=""`) {
		t.Errorf("add page with nothing shared: got %d, want an empty URL field", r.code)
	}

	r = get(t, s.Handler(), "/add/to?"+url.Values{"url": {"https://example.com/blog"}, "title": {"Example Blog"},
		"place": {place}, "as": {"feed"}}.Encode())
	want := fmt.Sprintf("/feeds/%d/sources/new?section=%d&url=https%%3A%%2F%%2Fexample.com%%2Fblog", f.ID, tech.ID)
	if r.code != http.StatusSeeOther || r.location != want {
		t.Fatalf("add source: got %d to %q, want %q", r.code, r.location, want)
	}
	r = get(t, s.Handler(), r.location)
	if !strings.Contains(r.body, `value="https://example.com/blog"`) ||
		!strings.Contains(r.body, fmt.Sprintf(`<option value="%d" selected>`, tech.ID)) {
		t.Error("the source form doesn't have the address and section filled in")
	}

	r = get(t, s.Handler(), "/add/to?"+url.Values{"url": {"https://example.com/blog"}, "title": {"Example Blog"},
		"place": {place}, "as": {"email"}}.Encode())
	want = fmt.Sprintf("/feeds/%d/sources/new-email?section=%d&title=Example+Blog", f.ID, tech.ID)
	if r.location != want {
		t.Fatalf("email source: went to %q, want %q", r.location, want)
	}
	r = get(t, s.Handler(), r.location)
	if !strings.Contains(html.UnescapeString(r.body), `name="title" value="Example Blog"`) {
		t.Error("the email source form isn't named after the page")
	}

	if r = get(t, s.Handler(), "/add/to?place=nonsense"); r.code != http.StatusNotFound {
		t.Errorf("bad place: got %d, want 404", r.code)
	}
}
