package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"myfeed/internal/manage/login"
)

// as makes a request with the session cookie, if there is one, returning
// the response and any session cookie it sets.
func as(t *testing.T, h http.Handler, method, path, session string, form url.Values) (response, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "myfeed_session", Value: session})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var set string
	for _, c := range rec.Result().Cookies() {
		if c.Name == "myfeed_session" {
			set = c.Value
		}
	}
	return response{rec.Code, rec.Body.String(), rec.Header().Get("Location")}, set
}

func setPassword(t *testing.T, s *testServer, pw string) {
	t.Helper()
	hash, err := login.Hash(pw)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetPassword(context.Background(), hash); err != nil {
		t.Fatal(err)
	}
}

func TestOpenWithoutPassword(t *testing.T) {
	s, _ := newServer(t)
	if r := get(t, s.Handler(), "/feeds"); r.code != http.StatusOK {
		t.Fatalf("feeds: got %d, want 200", r.code)
	}
	if r := get(t, s.Handler(), "/login"); r.code != http.StatusSeeOther || r.location != "/" {
		t.Fatalf("login with no password: got %d to %q, want a redirect to /", r.code, r.location)
	}
	if r := get(t, s.Handler(), "/settings"); strings.Contains(r.body, "Log out") {
		t.Fatal("settings offers Log out with no password set")
	}
}

func TestLogin(t *testing.T) {
	s, _ := newServer(t)
	h := s.Handler()
	setPassword(t, s, "hunter2")

	r, _ := as(t, h, "GET", "/feeds/new?x=1", "", nil)
	if r.code != http.StatusSeeOther || r.location != "/login?next=%2Ffeeds%2Fnew%3Fx%3D1" {
		t.Fatalf("signed out: got %d to %q, want the login page with next", r.code, r.location)
	}
	r, _ = as(t, h, "POST", "/feeds", "", url.Values{"name": {"Morning"}})
	if r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, "/login") {
		t.Fatalf("signed-out post: got %d to %q, want the login page", r.code, r.location)
	}
	if r, _ = as(t, h, "GET", "/login", "", nil); r.code != http.StatusOK || !strings.Contains(r.body, `type="password"`) ||
		strings.Contains(r.body, `href="/feeds"`) {
		t.Fatalf("login page: got %d, want the form without the nav", r.code)
	}

	r, session := as(t, h, "POST", "/login", "", url.Values{"password": {"wrong"}, "next": {"/feeds"}})
	if session != "" || !strings.Contains(r.body, "That isn&#39;t the password.") {
		t.Fatalf("wrong password: got session %q, body without the error", session)
	}

	r, session = as(t, h, "POST", "/login", "", url.Values{"password": {"hunter2"}, "next": {"/feeds/new?x=1"}})
	if session == "" || r.code != http.StatusSeeOther || r.location != "/feeds/new?x=1" {
		t.Fatalf("right password: got %d to %q, session %q", r.code, r.location, session)
	}
	if r, _ = as(t, h, "GET", "/feeds", session, nil); r.code != http.StatusOK {
		t.Fatalf("signed in: got %d, want 200", r.code)
	}
	if r, _ = as(t, h, "GET", "/settings", session, nil); !strings.Contains(r.body, "Log out") {
		t.Fatal("settings doesn't offer Log out")
	}
	if r, _ = as(t, h, "GET", "/login?next=/saved", session, nil); r.location != "/saved" {
		t.Fatalf("login page while signed in: got to %q, want /saved", r.location)
	}

	r, _ = as(t, h, "POST", "/logout", session, url.Values{})
	if r.location != "/login" {
		t.Fatalf("logout: got to %q, want /login", r.location)
	}
	if r, _ = as(t, h, "GET", "/feeds", session, nil); r.code != http.StatusSeeOther {
		t.Fatalf("after logout: got %d, want a redirect", r.code)
	}
}

func TestLoginStaysOnSite(t *testing.T) {
	s, _ := newServer(t)
	setPassword(t, s, "pw")
	for _, next := range []string{"", "//evil.example", `/\evil.example`, "https://evil.example/", "feeds", "/login"} {
		r, _ := as(t, s.Handler(), "POST", "/login", "", url.Values{"password": {"pw"}, "next": {next}})
		if r.location != "/" {
			t.Errorf("next %q: went to %q, want /", next, r.location)
		}
	}
}

func TestNewPasswordSignsOut(t *testing.T) {
	s, _ := newServer(t)
	setPassword(t, s, "old")
	_, session := as(t, s.Handler(), "POST", "/login", "", url.Values{"password": {"old"}})
	setPassword(t, s, "new")
	if r, _ := as(t, s.Handler(), "GET", "/feeds", session, nil); r.code != http.StatusSeeOther {
		t.Fatalf("old session after a new password: got %d, want a redirect", r.code)
	}
}
