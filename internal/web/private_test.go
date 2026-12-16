package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"paperwait/internal/builder/fetch"
)

// A page on the server's own network isn't read, even to save it.
func TestSavesNothingPrivate(t *testing.T) {
	s, _ := newServer(t)
	s.Builder.Fetcher = fetch.New()
	inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<title>Inside</title>`))
	}))
	defer inside.Close()
	if r := post(t, s.Handler(), "/add/save", url.Values{"url": {inside.URL}}); r.code != http.StatusSeeOther {
		t.Fatalf("saving it: got %d", r.code)
	}
	if r := get(t, s.Handler(), "/saved"); !strings.Contains(r.body, inside.URL) || strings.Contains(r.body, "Inside") {
		t.Error("the Saved page should have the link, without the page's title")
	}
}

// A source's URL can hold a secret, so it stays out of the address of the
// page after a post, which web servers log.
func TestNoticesLeaveOutSourceURLs(t *testing.T) {
	s, st := newServer(t)
	f, _ := feedWithEditions(t, st, "Morning", "0 6 * * *")
	path := "/feeds/" + itoa(f.ID) + "/sources"
	secret := "http://127.0.0.1:1/feed?token=SECRET"
	r := post(t, s.Handler(), path, url.Values{"url": {secret}})
	if !strings.Contains(r.location, "Added+127.0.0.1") || strings.Contains(r.location, "SECRET") {
		t.Errorf("adding: got to %q, want its host and no URL", r.location)
	}
	src, err := s.sourceByURL(nil, f, secret)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "/filters/choices", "/delete"} {
		r := post(t, s.Handler(), path+"/"+itoa(src.ID)+p, url.Values{"url": {secret}})
		if !strings.Contains(r.location, "msg=") || strings.Contains(r.location, "SECRET") {
			t.Errorf("%q: got to %q, want a message without the URL", p, r.location)
		}
	}
}
