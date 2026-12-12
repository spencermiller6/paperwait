package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"paperwait/internal/manage/login"
)

// mailbox gets each email sent through it, as its address and text.
type mailbox chan [2]string

func (m mailbox) Mail(_ context.Context, to, _, text string) error {
	m <- [2]string{to, text}
	return nil
}

// await is the next email sent, failing the test if none comes soon.
func (m mailbox) await(t *testing.T) [2]string {
	t.Helper()
	select {
	case got := <-m:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("no email was sent")
		return [2]string{}
	}
}

// none fails the test if an email is sent soon.
func (m mailbox) none(t *testing.T) {
	t.Helper()
	select {
	case got := <-m:
		t.Fatalf("emailed %s, want nothing", got[0])
	case <-time.After(200 * time.Millisecond):
	}
}

var linkRE = regexp.MustCompile(`https://pw\.example/login/password\?token=([A-Za-z0-9_-]+)`)

func TestForgotPassword(t *testing.T) {
	s, st, db := newServerAt(t, t.TempDir()+"/test.db")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mail := make(mailbox, 4)
	h := Handler(st, s.Builder, nil, &login.Links{Mail: mail, URL: "https://pw.example"}, log)

	// Without links set up, there's no Forgot password.
	if r, _ := as(t, s.handler, "GET", "/login", "", nil); strings.Contains(r.body, "/login/forgot") {
		t.Error("login page offers Forgot password without links set up")
	}
	if r, _ := as(t, s.handler, "GET", "/login/forgot", "", nil); r.code != http.StatusNotFound {
		t.Errorf("forgot page without links: got %d, want 404", r.code)
	}

	if r, _ := as(t, h, "GET", "/login", "", nil); !strings.Contains(r.body, `href="/login/forgot"`) {
		t.Error("login page doesn't offer Forgot password")
	}
	if r, _ := as(t, h, "GET", "/login/forgot", "", nil); r.code != http.StatusOK || !strings.Contains(r.body, `action="/login/forgot"`) {
		t.Fatalf("forgot page: got %d", r.code)
	}

	// Whether or not there's an account, it says the same.
	ask := func(email string) {
		t.Helper()
		r, _ := as(t, h, "POST", "/login/forgot", "", url.Values{"email": {email}})
		if r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, "/login?") ||
			message(r) != "If there's an account for that email, a link to set its password is on its way." {
			t.Fatalf("asking for %s: got %d to %q", email, r.code, r.location)
		}
	}
	ask("nobody@example.com")
	mail.none(t)
	ask(" ME@example.com ")
	got := mail.await(t)
	m := linkRE.FindStringSubmatch(got[1])
	if got[0] != "me@example.com" || m == nil {
		t.Fatalf("emailed %s: %q, want a link", got[0], got[1])
	}
	token := m[1]

	// Another within 5 minutes isn't sent; the first link still works.
	ask("me@example.com")
	mail.none(t)

	page := "/login/password?" + url.Values{"token": {token}}.Encode()
	if r, _ := as(t, h, "GET", page, "", nil); r.code != http.StatusOK || !strings.Contains(r.body, `name="token" value="`+token+`"`) {
		t.Fatalf("link: got %d, want the form with the token", r.code)
	}
	for _, f := range []url.Values{
		{"token": {token}, "new_password": {"new one"}, "again": {"other"}},
		{"token": {token}, "new_password": {""}, "again": {""}},
	} {
		if r, _ := as(t, h, "POST", "/login/password", "", f); r.code != http.StatusOK || formError(r) == "" {
			t.Errorf("%v: got %d, want the form again with a problem", f, r.code)
		}
	}
	r, _ := as(t, h, "POST", "/login/password", "", url.Values{"token": {token}, "new_password": {"new one"}, "again": {"new one"}})
	if r.code != http.StatusSeeOther || message(r) != "Your password is set. Log in with it." {
		t.Fatalf("setting it: got %d to %q", r.code, r.location)
	}

	// It signs out every browser, and the new password logs in.
	if r, _ := as(t, h, "GET", "/feeds", s.session, nil); r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, "/login") {
		t.Errorf("old session after setting it: got %d to %q, want signed out", r.code, r.location)
	}
	logIn(t, h, "me@example.com", "new one")

	// The link is used up.
	for _, try := range []func() response{
		func() response { r, _ := as(t, h, "GET", page, "", nil); return r },
		func() response {
			r, _ := as(t, h, "POST", "/login/password", "", url.Values{"token": {token}, "new_password": {"x"}, "again": {"x"}})
			return r
		},
	} {
		if r := try(); r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, "/login/forgot") || !strings.Contains(message(r), "used") {
			t.Errorf("used link: got %d to %q", r.code, r.location)
		}
	}

	// A link older than a day doesn't work, and a new one can be asked for.
	if _, err := db.Exec(`DELETE FROM password_links`); err != nil {
		t.Fatal(err)
	}
	ask("me@example.com")
	token = linkRE.FindStringSubmatch(mail.await(t)[1])[1]
	if _, err := db.Exec(`UPDATE password_links SET created_at = ?`, time.Now().Add(-login.LinkAge-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if r, _ := as(t, h, "GET", "/login/password?token="+token, "", nil); r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, "/login/forgot") {
		t.Errorf("day-old link: got %d to %q", r.code, r.location)
	}
	ask("me@example.com")
	mail.await(t)
}
