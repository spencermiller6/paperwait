package admin

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"paperwait/internal/builder"
	"paperwait/internal/builder/fetch"
	"paperwait/internal/manage/twofactor"
	"paperwait/internal/store"
)

type response struct {
	code     int
	body     string
	location string
	cookie   string // the admin cookie it sets, if any
}

func do(t *testing.T, h http.Handler, method, path, session string, form url.Values) response {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: cookie, Value: session})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	r := response{code: rec.Code, body: rec.Body.String(), location: rec.Header().Get("Location")}
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookie {
			r.cookie = c.Value
		}
	}
	return r
}

// setup is an admin site with one admin, "boss", whose password is "pw",
// and the secret its codes come from.
func setup(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := twofactor.New("boss")
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte("pw"), bcrypt.MinCost)
	if _, err := st.AddAdmin(ctx, "boss", hash, key.Secret()); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return Handler(st, &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log}, log), st, key.Secret()
}

func TestLogin(t *testing.T) {
	h, st, secret := setup(t)
	now := time.Now()

	if r := do(t, h, "GET", "/", "", nil); r.location != "/login" {
		t.Fatalf("signed out: got %d to %q, want the login page", r.code, r.location)
	}
	if r := do(t, h, "POST", "/accounts", "", url.Values{"email": {"x@example.com"}}); !strings.HasPrefix(r.location, "/login?err=") {
		t.Fatalf("signed-out post: got to %q, want the login page saying so", r.location)
	}
	// A session from the accounts' site is no use here.
	if r := do(t, h, "GET", "/", "anything", nil); r.location != "/login" {
		t.Fatalf("made-up session: got to %q", r.location)
	}

	code := twofactor.Code(secret, now)
	for _, wrong := range []url.Values{
		{"name": {"boss"}, "password": {"wrong"}, "code": {code}},
		{"name": {"nobody"}, "password": {"pw"}, "code": {code}},
		{"name": {"boss"}, "password": {"pw"}, "code": {"000000"}},
		{"name": {"boss"}, "password": {"pw"}},
	} {
		if r := do(t, h, "POST", "/login", "", wrong); r.cookie != "" || !strings.Contains(r.body, "don&#39;t match an admin") {
			t.Fatalf("%v: got a session, or no error", wrong)
		}
	}
	r := do(t, h, "POST", "/login", "", url.Values{"name": {"Boss"}, "password": {"pw"}, "code": {code}})
	if r.cookie == "" || r.location != "/" {
		t.Fatalf("right name, password and code: got %d to %q, no session", r.code, r.location)
	}
	session := r.cookie
	if r := do(t, h, "GET", "/", session, nil); r.code != http.StatusOK || !strings.Contains(r.body, "Signed in as boss for 15 minutes") {
		t.Fatalf("signed in: got %d, or no session time", r.code)
	}
	if r := do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {"pw"}, "code": {code}}); r.cookie != "" ||
		!strings.Contains(r.body, "used already") {
		t.Fatal("a code logged in twice")
	}

	// Sessions end on time, however much they're used.
	if err := st.AddAdminSession(context.Background(), 1, tokenHash("old"), now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "GET", "/", "old", nil); r.location != "/login" {
		t.Fatalf("ended session: got %d to %q", r.code, r.location)
	}

	if r := do(t, h, "POST", "/logout", session, url.Values{}); r.location != "/login" {
		t.Fatalf("logout: got to %q", r.location)
	}
	if r := do(t, h, "GET", "/", session, nil); r.location != "/login" {
		t.Fatal("still signed in after logging out")
	}
}

// signIn adds a session for the admin, as logging in would.
func signIn(t *testing.T, st *store.Store) string {
	t.Helper()
	if err := st.AddAdminSession(context.Background(), 1, tokenHash("s"), time.Now().Add(SessionLength)); err != nil {
		t.Fatal(err)
	}
	return "s"
}

func TestAccounts(t *testing.T) {
	h, st, _ := setup(t)
	ctx := context.Background()
	session := signIn(t, st)

	add := func(email, pw, again string) response {
		return do(t, h, "POST", "/accounts", session, url.Values{"email": {email}, "password": {pw}, "again": {again}})
	}
	for _, bad := range [][3]string{{"not an email", "pw", "pw"}, {"a@example.com", "pw", "other"}, {"a@example.com", "", ""}} {
		if r := add(bad[0], bad[1], bad[2]); !strings.Contains(r.location, "err=") {
			t.Fatalf("adding %q: got to %q, want an error", bad, r.location)
		}
	}
	if r := add("A Person <a@example.com>", "secret", "secret"); strings.Contains(r.location, "err=") {
		t.Fatalf("adding: got to %q", r.location)
	}
	if r := add("A@example.com", "secret", "secret"); !strings.Contains(r.location, "already") {
		t.Fatalf("adding it again: got to %q", r.location)
	}
	acc, hash, err := st.FindAccount(ctx, "a@example.com")
	if err != nil || bcrypt.CompareHashAndPassword(hash, []byte("secret")) != nil {
		t.Fatalf("added account: %v, or the wrong password", err)
	}
	if r := do(t, h, "GET", "/", session, nil); !strings.Contains(r.body, "a@example.com") || !strings.Contains(r.body, "0 feeds") {
		t.Fatal("the list doesn't show the account")
	}
	page := "/accounts/" + strconv.FormatInt(acc.ID, 10)
	if r := do(t, h, "GET", page, session, nil); r.code != http.StatusOK || !strings.Contains(r.body, "It's off") {
		t.Fatalf("account page: got %d", r.code)
	}
	if r := do(t, h, "GET", "/accounts/999", session, nil); r.code != http.StatusNotFound {
		t.Fatalf("no such account: got %d", r.code)
	}

	if err := st.AddSession(ctx, acc.ID, "browser"); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "POST", page+"/password", session, url.Values{"password": {"new"}, "again": {"nope"}}); !strings.Contains(r.location, "err=") {
		t.Fatal("set a password that didn't match")
	}
	if r := do(t, h, "POST", page+"/password", session, url.Values{"password": {"new"}, "again": {"new"}}); strings.Contains(r.location, "err=") {
		t.Fatalf("setting password: got to %q", r.location)
	}
	if _, hash, _ := st.FindAccount(ctx, "a@example.com"); bcrypt.CompareHashAndPassword(hash, []byte("new")) != nil {
		t.Fatal("the password didn't change")
	}
	if id, _ := st.SessionAccount(ctx, "browser"); id != 0 {
		t.Fatal("the account's browser is still signed in")
	}

	if err := st.SetTOTPSecret(ctx, acc.ID, "JBSWY3DPEHPK3PXP", 1, ""); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "POST", page+"/two-factor/off", session, url.Values{}); strings.Contains(r.location, "err=") {
		t.Fatalf("turning off two-factor: got to %q", r.location)
	}
	if acc, _ := st.GetAccount(ctx, acc.ID); acc.TwoFactor {
		t.Fatal("two-factor login is still on")
	}

	if _, err := st.As(acc.ID).CreateFeed(ctx, "Morning", "0 6 * * *", "UTC"); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "POST", page+"/delete", session, url.Values{"email": {"b@example.com"}}); !strings.Contains(r.location, "err=") {
		t.Fatal("deleted without the right email")
	}
	if r := do(t, h, "POST", page+"/delete", session, url.Values{"email": {" A@EXAMPLE.com "}}); strings.Contains(r.location, "err=") {
		t.Fatalf("deleting: got to %q", r.location)
	}
	if _, err := st.GetAccount(ctx, acc.ID); err == nil {
		t.Fatal("the account is still there")
	}
	if feeds, _ := st.ListFeeds(ctx); len(feeds) != 0 {
		t.Fatalf("its feeds are still there: %v", feeds)
	}
}

func TestCrossSitePost(t *testing.T) {
	h, st, _ := setup(t)
	req := httptest.NewRequest("POST", "/accounts", strings.NewReader("email=x%40example.com&password=pw&again=pw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.AddCookie(&http.Cookie{Name: cookie, Value: signIn(t, st)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site post: got %d, want 403", rec.Code)
	}
}

func TestCheckName(t *testing.T) {
	for name, ok := range map[string]bool{"boss": true, "": false, "two words": false, strings.Repeat("x", 65): false} {
		if err := CheckName(name); (err == nil) != ok {
			t.Errorf("%q: got %v", name, err)
		}
	}
}
