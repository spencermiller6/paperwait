package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"paperwait/internal/manage/twofactor"
)

// postWith sends a form with the cookies, returning the response and the
// cookies it sets, by name.
func postWith(t *testing.T, h http.Handler, path string, form url.Values, cookies ...*http.Cookie) (response, map[string]string) {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	set := map[string]string{}
	for _, c := range rec.Result().Cookies() {
		set[c.Name] = c.Value
	}
	return response{rec.Code, rec.Body.String(), rec.Header().Get("Location")}, set
}

func TestTwoFactorLogin(t *testing.T) {
	s, st, _ := newServerAt(t, t.TempDir()+"/test.db")
	ctx := context.Background()
	elsewhere := logIn(t, s.handler, "me@example.com", testPassword)

	r, _ := as(t, s.handler, "GET", "/account", s.session, nil)
	if !strings.Contains(r.body, "Two-factor login is off") || !strings.Contains(r.body, `href="/account/two-factor"`) {
		t.Fatal("the Account page doesn't offer to turn two-factor login on")
	}
	r, _ = as(t, s.handler, "GET", "/account/two-factor", s.session, nil)
	m := regexp.MustCompile(`name="secret" value="([A-Z2-7]+)"`).FindStringSubmatch(r.body)
	if m == nil || !strings.Contains(r.body, `src="data:image/png;base64,`) {
		t.Fatalf("setup page: got %d without a secret and QR code", r.code)
	}
	secret := m[1]
	now := time.Now()
	turnOn := func(code, pw string) response {
		r, _ := as(t, s.handler, "POST", "/account/two-factor", s.session,
			url.Values{"secret": {secret}, "code": {code}, "current_password": {pw}})
		return r
	}
	for _, bad := range [][2]string{{"000000", testPassword}, {twofactor.Code(secret, now), "wrong"}} {
		if r := turnOn(bad[0], bad[1]); !strings.Contains(r.location, "err=") {
			t.Fatalf("turning on with %q: got to %q, want an error", bad, r.location)
		}
	}
	if acc, _ := st.GetAccount(ctx, st.Account()); acc.TwoFactor {
		t.Fatal("a refused turn-on turned two-factor login on")
	}
	r = turnOn(twofactor.Code(secret, now), testPassword)
	backups := backupCodesIn(r.body)
	if r.code != http.StatusOK || len(backups) != twofactor.BackupCodes || !strings.Contains(r.body, "Two-factor login is on") {
		t.Fatalf("turning on: got %d to %q with %d backup codes", r.code, r.location, len(backups))
	}
	if r, _ := as(t, s.handler, "GET", "/feeds", s.session, nil); r.code != http.StatusOK {
		t.Fatalf("this browser after turning on: got %d, want 200", r.code)
	}
	if r, _ := as(t, s.handler, "GET", "/feeds", elsewhere, nil); r.code != http.StatusSeeOther {
		t.Fatal("another browser is still signed in after turning on")
	}

	// The password alone now leads to the code page, not a session.
	r, set := postWith(t, s.handler, "/login", url.Values{"email": {"me@example.com"}, "password": {testPassword},
		"next": {"/saved"}})
	if set["paperwait_session"] != "" || set["paperwait_pending"] == "" || !strings.Contains(r.body, `name="code"`) {
		t.Fatalf("password with two-factor on: got cookies %v, want only a pending one and the code page", set)
	}
	pending := &http.Cookie{Name: "paperwait_pending", Value: set["paperwait_pending"]}
	code := func(c string) (response, map[string]string) {
		return postWith(t, s.handler, "/login/code", url.Values{"code": {c}, "next": {"/saved"}}, pending)
	}
	if r, set := code(twofactor.Code(secret, now)); set["paperwait_session"] != "" ||
		!strings.Contains(r.body, "used already") {
		t.Fatal("the code used to turn it on logged in again")
	}
	if r, set := code("123456"); set["paperwait_session"] != "" || !strings.Contains(r.body, "the right code") {
		t.Fatal("a wrong code logged in")
	}
	r, set = code(twofactor.Code(secret, now.Add(30*time.Second)))
	if set["paperwait_session"] == "" || r.location != "/saved" {
		t.Fatalf("right code: got %d to %q, cookies %v", r.code, r.location, set)
	}
	if r, set := code(twofactor.Code(secret, now.Add(30*time.Second))); set["paperwait_session"] != "" ||
		!strings.Contains(r.location, "/login") {
		t.Fatal("a finished pending login logged in again")
	}
	if r, set := postWith(t, s.handler, "/login/code", url.Values{"code": {"123456"}}); set["paperwait_session"] != "" ||
		!strings.Contains(r.location, "err=") {
		t.Fatal("a code without a pending login didn't send back to log in")
	}

	// A backup code works once in place of a code.
	backupLogin := func(c string) (response, map[string]string) {
		_, set := postWith(t, s.handler, "/login", url.Values{"email": {"me@example.com"}, "password": {testPassword}})
		pending := &http.Cookie{Name: "paperwait_pending", Value: set["paperwait_pending"]}
		return postWith(t, s.handler, "/login/code", url.Values{"code": {c}, "next": {"/saved"}}, pending)
	}
	if r, set := backupLogin(strings.ToUpper(backups[0])); set["paperwait_session"] == "" ||
		!strings.Contains(r.location, "9+are+left") {
		t.Fatalf("backup code: got to %q, cookies %v", r.location, set)
	}
	if _, set := backupLogin(backups[0]); set["paperwait_session"] != "" {
		t.Fatal("a backup code logged in twice")
	}
	if r, _ := as(t, s.handler, "GET", "/account", s.session, nil); !strings.Contains(r.body, "You have 9 backup codes left") {
		t.Fatal("the Account page doesn't count the backup codes left")
	}
	r, _ = as(t, s.handler, "POST", "/account/two-factor/backup-codes", s.session,
		url.Values{"code": {backups[1]}, "current_password": {testPassword}})
	fresh := backupCodesIn(r.body)
	if len(fresh) != twofactor.BackupCodes {
		t.Fatalf("new backup codes: got %d to %q", r.code, r.location)
	}
	if _, set := backupLogin(backups[2]); set["paperwait_session"] != "" {
		t.Fatal("an old backup code still works after making new ones")
	}

	// Too many wrong codes end the pending login.
	_, set = postWith(t, s.handler, "/login", url.Values{"email": {"me@example.com"}, "password": {testPassword}})
	pending = &http.Cookie{Name: "paperwait_pending", Value: set["paperwait_pending"]}
	for range 5 {
		r, _ = code("000000")
	}
	if !strings.Contains(r.location, "Too+many") {
		t.Fatalf("after %d wrong codes: got to %q", 5, r.location)
	}

	// Turning it off needs the password and a code.
	off := func(c, pw string) response {
		r, _ := as(t, s.handler, "POST", "/account/two-factor/off", s.session,
			url.Values{"code": {c}, "current_password": {pw}})
		return r
	}
	if r := off(twofactor.Code(secret, now), "wrong"); !strings.Contains(r.location, "err=") {
		t.Fatal("turned off with the wrong password")
	}
	if r := off("000000", testPassword); !strings.Contains(r.location, "err=") {
		t.Fatal("turned off with a wrong code")
	}
	if r := off(fresh[0], testPassword); strings.Contains(r.location, "err=") {
		t.Fatalf("turning off with a backup code: got to %q", r.location)
	}
	if n, _ := st.BackupCodesLeft(ctx, st.Account()); n != 0 {
		t.Fatalf("%d backup codes are left after turning it off", n)
	}
	logIn(t, s.handler, "me@example.com", testPassword)
}

// backupCodesIn finds the backup codes a page shows.
func backupCodesIn(body string) []string {
	_, list, _ := strings.Cut(body, `<pre class="codes">`)
	list, _, _ = strings.Cut(list, "</pre>")
	return strings.Fields(list)
}

// Codes sent all at once get no more tries than ones sent in turn.
func TestCodesAtOnce(t *testing.T) {
	s, st := newServer(t)
	key, err := twofactor.New("me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetTOTPSecret(context.Background(), st.Account(), key.Secret(), 0, nil, ""); err != nil {
		t.Fatal(err)
	}
	_, set := postWith(t, s.handler, "/login", url.Values{"email": {"me@example.com"}, "password": {testPassword}})
	pending := &http.Cookie{Name: "paperwait_pending", Value: set["paperwait_pending"]}
	var checked atomic.Int64
	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A code that's checked and wrong shows the form again, or for
			// the last one clears the cookie.
			r, set := postWith(t, s.handler, "/login/code", url.Values{"code": {"not one"}}, pending)
			if _, cleared := set["paperwait_pending"]; cleared || r.code == http.StatusOK {
				checked.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := checked.Load(); n != 5 {
		t.Errorf("%d of 40 codes sent at once were checked, want 5", n)
	}
	if _, set := postWith(t, s.handler, "/login/code", url.Values{"code": {twofactor.Code(key.Secret(), time.Now())}}, pending); set["paperwait_session"] != "" {
		t.Error("the right code logged in after the tries ran out")
	}
}
