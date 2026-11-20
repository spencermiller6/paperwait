package ktn

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeServer answers like Kill the Newsletter: it refuses requests that
// don't look like they came from its own pages, makes feeds with JSON, and
// answers deletions with a redirect home.
func fakeServer(t *testing.T) (*httptest.Server, map[string]bool) {
	feeds := map[string]bool{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("CSRF-Protection") != "true" || r.Header.Get("Origin") != srv.URL {
			http.Error(w, "CSRF protection failed", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/feeds":
			if r.Header.Get("Accept") != "application/json" || r.FormValue("title") == "" {
				http.Error(w, "bad", http.StatusUnprocessableEntity)
				return
			}
			id := "abc123"
			feeds[id] = true
			json.NewEncoder(w).Encode(map[string]string{"feedId": id, "email": id + "@x", "feed": srv.URL + "/feeds/" + id + ".xml"})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/feeds/"):
			id := strings.TrimPrefix(r.URL.Path, "/feeds/")
			if !feeds[id] {
				http.NotFound(w, r)
				return
			}
			delete(feeds, id)
			http.Redirect(w, r, "/", http.StatusSeeOther)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, feeds
}

func TestCreateAndDelete(t *testing.T) {
	srv, feeds := fakeServer(t)
	c := &Client{Base: srv.URL + "/", HTTP: srv.Client()}
	ctx := context.Background()

	feed, err := c.Create(ctx, "Packages")
	if err != nil {
		t.Fatal(err)
	}
	if feed != srv.URL+"/feeds/abc123.xml" || !c.Owns(feed) || !feeds["abc123"] {
		t.Fatalf("made %q", feed)
	}
	if got := c.Address(feed); got != "abc123@127.0.0.1" {
		t.Errorf("address %q", got)
	}
	if got := c.SettingsURL(feed); got != srv.URL+"/feeds/abc123" {
		t.Errorf("settings %q", got)
	}

	if err := c.Delete(ctx, feed); err != nil || feeds["abc123"] {
		t.Fatalf("delete: %v, %v", err, feeds)
	}
	// Already gone counts as deleted.
	if err := c.Delete(ctx, feed); err != nil {
		t.Errorf("delete again: %v", err)
	}

	if _, err := c.Create(ctx, ""); err == nil {
		t.Error("made a feed without a title")
	}
}

func TestOwns(t *testing.T) {
	c := &Client{Base: "https://ktn.example"}
	for url, want := range map[string]bool{
		"https://ktn.example/feeds/abc.xml":      true,
		"https://ktn.example/feeds/abc":          false,
		"https://ktn.example/feeds/a/b.xml":      false,
		"https://other.example/feeds/abc.xml":    false,
		"https://ktn.example.evil/feeds/abc.xml": false,
	} {
		if c.Owns(url) != want {
			t.Errorf("Owns(%q) = %v", url, !want)
		}
	}
	if (&Client{}).Owns("https://ktn.example/feeds/abc.xml") {
		t.Error("owns a feed without a server")
	}
	if _, err := (&Client{}).Create(context.Background(), "x"); err == nil {
		t.Error("made a feed without a server")
	}
}
