package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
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

func TestSaveLink(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/article" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `<html><head><title>Plain title</title>
			<meta property="og:title" content="A  good
			read"><meta property="og:site_name" content="The Paper">
			<meta name="description" content="What it's about."></head><body></body></html>`)
	}))
	defer page.Close()

	// The add page saves it, in the folder named, from what the page says.
	if r := get(t, h, "/add?url="+url.QueryEscape(page.URL+"/article")); !strings.Contains(r.body, `formaction="/add/save"`) {
		t.Fatalf("the add page should offer to save it: %s", r.body)
	}
	r := post(t, h, "/add/save", url.Values{"url": {page.URL + "/article"}, "folder": {" Later "}})
	saved, _ := st.ListSaved(ctx)
	if len(saved) != 1 || r.location != "/saved#saved-"+itoa(saved[0].ID) {
		t.Fatalf("save: code=%d location=%q saved=%+v", r.code, r.location, saved)
	}
	if got := saved[0]; got.Title != "A good read" || got.SourceName != "The Paper" || got.Summary != "What it's about." ||
		got.Folder != "Later" || got.Link != page.URL+"/article" {
		t.Errorf("saved = %+v", got)
	}
	r = get(t, h, "/saved")
	if !strings.Contains(r.body, "<h2>Later</h2>") || !strings.Contains(r.body, `id="saved-`+itoa(saved[0].ID)+`"`) ||
		!strings.Contains(r.body, "The Paper · ") {
		t.Errorf("saved page: %s", r.body)
	}
	// The add page offers the folders there are.
	if r := get(t, h, "/add"); !strings.Contains(r.body, `<option value="Later">`) {
		t.Errorf("the add page should offer the folders: %s", r.body)
	}

	// Saving it again keeps the one it has.
	r = post(t, h, "/add/save", url.Values{"url": {page.URL + "/article"}, "title": {"Another"}})
	if again, _ := st.ListSaved(ctx); len(again) != 1 || again[0].Title != "A good read" ||
		r.location != "/saved#saved-"+itoa(saved[0].ID) {
		t.Errorf("saving again: location=%q saved=%+v", r.location, again)
	}

	// The title it was shared with comes first, and a page that can't be read
	// is still saved, from its domain.
	post(t, h, "/add/save", url.Values{"url": {page.URL + "/gone"}, "title": {"Shared title"}})
	post(t, h, "/add/save", url.Values{"url": {page.URL + "/gone?2"}})
	all, _ := st.ListSaved(ctx)
	if len(all) != 3 || all[1].Title != "Shared title" || all[1].SourceName != "127.0.0.1" || all[0].Title != page.URL+"/gone?2" {
		t.Errorf("saved = %+v", all)
	}

	for _, bad := range []string{"", "example.com", "ftp://example.com/", "https://"} {
		if r := post(t, h, "/add/save", url.Values{"url": {bad}}); r.code != http.StatusOK || formError(r) == "" {
			t.Errorf("url %q: code=%d, want the form with an error", bad, r.code)
		}
	}
}
