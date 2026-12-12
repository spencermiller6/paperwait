package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSuspendedAccount(t *testing.T) {
	s, st := newServer(t)
	h := s.Handler()
	ctx := context.Background()
	f, err := st.CreateFeed(ctx, "Morning", "0 6 * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if r := get(t, h, "/account"); strings.Contains(r.body, "suspended") || !strings.Contains(r.body, `action="/account/import"`) {
		t.Fatal("before suspending: the Account page says it's suspended, or has no Restore")
	}
	if err := st.SetSuspended(ctx, st.Account(), true); err != nil {
		t.Fatal(err)
	}

	// Everything else goes to the Account page, which says why.
	for _, path := range []string{"/", "/feeds", "/feeds/" + itoa(f.ID), "/settings", "/saved", "/add?url=x"} {
		if r := get(t, h, path); r.code != http.StatusSeeOther || r.location != "/account" {
			t.Errorf("GET %s: got %d to %q, want the Account page", path, r.code, r.location)
		}
	}
	for _, path := range []string{"/feeds", "/settings", "/account/import"} {
		if r := post(t, h, path, url.Values{"name": {"Evening"}}); r.code != http.StatusSeeOther || r.location != "/account" {
			t.Errorf("POST %s: got %d to %q, want the Account page", path, r.code, r.location)
		}
	}
	if _, err := st.GetFeed(ctx, "Evening"); err == nil {
		t.Error("a suspended account made a feed")
	}
	r := get(t, h, "/account")
	if r.code != http.StatusOK || !strings.Contains(r.body, "This account is suspended") {
		t.Fatalf("Account page: got %d, without saying it's suspended", r.code)
	}
	if strings.Contains(r.body, `action="/account/import"`) {
		t.Error("the Account page offers Restore while suspended")
	}
	if !strings.Contains(r.body, `href="/feeds/`+itoa(f.ID)+`/opml">Morning</a>`) {
		t.Error("the Account page doesn't offer the feed's OPML")
	}

	// Its backups, and its feeds' OPML, still download.
	for _, path := range []string{"/account/export", "/account/export?part=settings", "/feeds/" + itoa(f.ID) + "/opml"} {
		if r := get(t, h, path); r.code != http.StatusOK || r.location != "" {
			t.Errorf("GET %s: got %d to %q, want it", path, r.code, r.location)
		}
	}
	if r := post(t, h, "/logout", nil); r.location != "/login" {
		t.Errorf("logging out: got to %q", r.location)
	}

	if err := st.SetSuspended(ctx, st.Account(), false); err != nil {
		t.Fatal(err)
	}
	session := logIn(t, s.handler, "me@example.com", testPassword)
	if r, _ := as(t, s.handler, "GET", "/feeds", session, nil); r.code != http.StatusOK {
		t.Errorf("resumed: /feeds got %d", r.code)
	}
}
