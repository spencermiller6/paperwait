package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"paperwait/internal/manage/login"
	"paperwait/internal/store"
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
		req.AddCookie(&http.Cookie{Name: "paperwait_session", Value: session})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var set string
	for _, c := range rec.Result().Cookies() {
		if c.Name == "paperwait_session" {
			set = c.Value
		}
	}
	return response{rec.Code, rec.Body.String(), rec.Header().Get("Location")}, set
}

// addAccount adds another account with the password.
func addAccount(t *testing.T, st *store.Store, email, pw string) store.Account {
	t.Helper()
	acc, err := st.AddAccount(context.Background(), email, nil)
	if err != nil {
		t.Fatal(err)
	}
	setPassword(t, st, acc.ID, pw)
	return acc
}

func TestLogin(t *testing.T) {
	s, _ := newServer(t)
	h := s.handler // signed out

	r, _ := as(t, h, "GET", "/feeds/new?x=1", "", nil)
	if r.code != http.StatusSeeOther || r.location != "/login?next=%2Ffeeds%2Fnew%3Fx%3D1" {
		t.Fatalf("signed out: got %d to %q, want the login page with next", r.code, r.location)
	}
	r, _ = as(t, h, "POST", "/feeds", "", url.Values{"name": {"Morning"}})
	if r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, "/login") {
		t.Fatalf("signed-out post: got %d to %q, want the login page", r.code, r.location)
	}
	if r, _ = as(t, h, "GET", "/login", "", nil); r.code != http.StatusOK || !strings.Contains(r.body, `type="password"`) ||
		!strings.Contains(r.body, `name="email"`) || strings.Contains(r.body, `href="/feeds"`) {
		t.Fatalf("login page: got %d, want the form without the nav", r.code)
	}

	for _, wrong := range []url.Values{
		{"email": {"me@example.com"}, "password": {"wrong"}},
		{"email": {"nobody@example.com"}, "password": {testPassword}},
	} {
		r, session := as(t, h, "POST", "/login", "", wrong)
		if session != "" || !strings.Contains(r.body, "That email and password don&#39;t match an account.") ||
			!strings.Contains(r.body, `value="`+wrong.Get("email")+`"`) {
			t.Fatalf("%v: got session %q, or a body without the error and the email", wrong, session)
		}
	}

	r, session := as(t, h, "POST", "/login", "", url.Values{"email": {" ME@Example.com "}, "password": {testPassword},
		"next": {"/feeds/new?x=1"}})
	if session == "" || r.code != http.StatusSeeOther || r.location != "/feeds/new?x=1" {
		t.Fatalf("right password, email in other case: got %d to %q, session %q", r.code, r.location, session)
	}
	if r, _ = as(t, h, "GET", "/feeds", session, nil); r.code != http.StatusOK {
		t.Fatalf("signed in: got %d, want 200", r.code)
	}
	if r, _ = as(t, h, "GET", "/account", session, nil); !strings.Contains(r.body, "Log out") ||
		!strings.Contains(r.body, "<strong>me@example.com</strong>") || !strings.Contains(r.body, `<a href="/account" class="current">Account</a>`) {
		t.Fatal("the Account page doesn't offer Log out, show the account's email, or mark its link current")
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

func TestAccountWithoutPasswordCantLogIn(t *testing.T) {
	s, st := newServer(t)
	if _, err := st.AddAccount(context.Background(), "new@example.com", nil); err != nil {
		t.Fatal(err)
	}
	// The last is the one its login is compared against.
	for _, pw := range []string{"", "anything", "no account has this password"} {
		if _, session := as(t, s.handler, "POST", "/login", "", url.Values{"email": {"new@example.com"},
			"password": {pw}}); session != "" {
			t.Fatalf("password %q: an account without a password logged in", pw)
		}
	}
}

func TestLoginStaysOnSite(t *testing.T) {
	s, _ := newServer(t)
	for _, next := range []string{"", "//evil.example", `/\evil.example`, "https://evil.example/", "feeds", "/login"} {
		r, _ := as(t, s.handler, "POST", "/login", "", url.Values{"email": {"me@example.com"},
			"password": {testPassword}, "next": {next}})
		if r.location != "/" {
			t.Errorf("next %q: went to %q, want /", next, r.location)
		}
	}
}

// TestAccountsKeepApart checks that another account sees none of the
// first's feeds, sources, stories, filters, saved stories or settings, and
// can't change them.
func TestAccountsKeepApart(t *testing.T) {
	s, st := newServer(t)
	ctx := context.Background()
	feed, err := st.CreateFeed(ctx, "Secretfeed", "0 6 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSource(ctx, feed.ID, store.SourceFields{URL: "https://example.com/a.xml"}); err != nil {
		t.Fatal(err)
	}
	srcs, _ := st.ListSources(ctx, feed.ID)
	published := time.Now().Add(-48 * time.Hour)
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "1", Title: "Secret story", PublishedAt: published}})
	items, err := st.PeriodItems(ctx, feed.ID, store.Period{Start: published.Add(-time.Hour), End: published.Add(time.Hour)})
	if err != nil || len(items) != 1 {
		t.Fatalf("items: %v, %v", items, err)
	}
	story := strconv.FormatInt(items[0].ID, 10)
	filter, err := st.SaveFilter(ctx, store.Filter{Name: "Secret filter", Action: store.Hide, Field: store.FieldTitle,
		Match: store.MatchContains, Pattern: "x"})
	if err != nil {
		t.Fatal(err)
	}
	set, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set.EmailTo = "secret@example.com"
	if err := st.SaveSettings(ctx, set); err != nil {
		t.Fatal(err)
	}
	feedPath := "/feeds/" + strconv.FormatInt(feed.ID, 10)
	sourcePath := feedPath + "/sources/" + strconv.FormatInt(srcs[0].ID, 10)
	filterPath := "/settings/filters/" + strconv.FormatInt(filter.ID, 10)

	otherAccount := addAccount(t, st, "other@example.com", "pw2")
	other := logIn(t, s.handler, "other@example.com", "pw2")
	for _, path := range []string{"/editions", "/feeds", "/feeds/failing", "/settings", "/settings/filters", "/saved", "/account", "/account/export"} {
		r, _ := as(t, s.handler, "GET", path, other, nil)
		if r.code != http.StatusOK {
			t.Fatalf("%s: got %d, want 200", path, r.code)
		}
		for _, secret := range []string{"Secretfeed", "example.com/a.xml", "Secret", "secret@example.com"} {
			if strings.Contains(r.body, secret) {
				t.Errorf("%s shows the other account's %q", path, secret)
			}
		}
	}
	for _, path := range []string{feedPath, feedPath + "/settings", feedPath + "/editions", feedPath + "/latest",
		feedPath + "/opml", sourcePath, filterPath} {
		if r, _ := as(t, s.handler, "GET", path, other, nil); r.code != http.StatusNotFound {
			t.Errorf("GET %s: got %d, want 404", path, r.code)
		}
	}
	for _, path := range []string{feedPath, feedPath + "/delete", sourcePath + "/delete", filterPath + "/delete",
		"/stories/" + story + "/save"} {
		as(t, s.handler, "POST", path, other, url.Values{"name": {"Taken"}, "saved": {"1"}})
	}
	if f, err := st.GetFeedByID(ctx, feed.ID); err != nil || f.Name != "Secretfeed" {
		t.Errorf("after the other account's posts, the feed is %+v, %v", f, err)
	}
	if got, _ := st.ListSources(ctx, feed.ID); len(got) != 1 {
		t.Errorf("after the other account's posts, the feed has %d sources, want 1", len(got))
	}
	if got, _ := st.ListFilters(ctx); len(got) != 2 { // with openAccount's Shorts filter
		t.Errorf("after the other account's posts, there are %d filters, want 2", len(got))
	}
	if saved, _ := st.As(0).ListSaved(ctx); len(saved) != 0 {
		t.Errorf("saved with no account: %v", saved)
	}
	r, _ := as(t, s.handler, "GET", "/saved", other, nil)
	if strings.Contains(r.body, "Secret story") {
		t.Error("the other account saved the first's story")
	}

	// The same feed name is fine in another account.
	if _, err := st.As(otherAccount.ID).CreateFeed(ctx, "Secretfeed", "0 6 * * *"); err != nil {
		t.Fatalf("other account's Secretfeed: %v", err)
	}
	if feeds, _ := st.ListFeeds(ctx); len(feeds) != 1 || feeds[0].ID != feed.ID {
		t.Fatalf("the first account's feeds: %+v", feeds)
	}
}

func TestChangePassword(t *testing.T) {
	s, _ := newServer(t)
	elsewhere := logIn(t, s.handler, "me@example.com", testPassword)
	change := func(current, pw, again string) response {
		r, _ := as(t, s.handler, "POST", "/account/password", s.session,
			url.Values{"current_password": {current}, "new_password": {pw}, "again": {again}})
		return r
	}
	for _, bad := range [][3]string{{"wrong", "new", "new"}, {testPassword, "new", "other"}, {testPassword, "", ""}} {
		if r := change(bad[0], bad[1], bad[2]); !strings.Contains(r.location, "err=") {
			t.Fatalf("%q: got to %q, want an error", bad, r.location)
		}
	}
	if _, session := as(t, s.handler, "POST", "/login", "", url.Values{"email": {"me@example.com"},
		"password": {testPassword}}); session == "" {
		t.Fatal("a refused change changed the password")
	}
	if r := change(testPassword, "new", "new"); r.code != http.StatusSeeOther || strings.Contains(r.location, "err=") {
		t.Fatalf("change: got %d to %q", r.code, r.location)
	}
	if r, _ := as(t, s.handler, "GET", "/feeds", s.session, nil); r.code != http.StatusOK {
		t.Fatalf("this browser after the change: got %d, want 200", r.code)
	}
	if r, _ := as(t, s.handler, "GET", "/feeds", elsewhere, nil); r.code != http.StatusSeeOther {
		t.Fatalf("another browser after the change: got %d, want a redirect", r.code)
	}
	logIn(t, s.handler, "me@example.com", "new")
}

func TestChangeEmail(t *testing.T) {
	s, st := newServer(t)
	addAccount(t, st, "taken@example.com", "pw2")
	change := func(email, current string) response {
		r, _ := as(t, s.handler, "POST", "/account/email", s.session,
			url.Values{"email": {email}, "current_password": {current}})
		return r
	}
	for _, bad := range [][2]string{{"new@example.com", "wrong"}, {"not an email", testPassword},
		{"Taken@example.com", testPassword}, {"", testPassword}} {
		if r := change(bad[0], bad[1]); !strings.Contains(r.location, "err=") {
			t.Fatalf("%q: got to %q, want an error", bad, r.location)
		}
	}
	link := login.NewToken()
	if _, err := st.AddPasswordLink(context.Background(), st.Account(), login.TokenHash(link), time.Now()); err != nil {
		t.Fatal(err)
	}
	if r := change("new@example.com", testPassword); strings.Contains(r.location, "err=") {
		t.Fatalf("change: got to %q", r.location)
	}
	if r, _ := as(t, s.handler, "GET", "/feeds", s.session, nil); r.code != http.StatusOK {
		t.Fatalf("this browser after the change: got %d, want 200", r.code)
	}
	logIn(t, s.handler, "new@example.com", testPassword)
	if _, session := as(t, s.handler, "POST", "/login", "", url.Values{"email": {"me@example.com"},
		"password": {testPassword}}); session != "" {
		t.Fatal("the old email still logs in")
	}
	if r, _ := as(t, s.handler, "POST", "/login/password", "", url.Values{"token": {link}, "new_password": {"taken"},
		"again": {"taken"}}); !strings.Contains(r.location, "err=") {
		t.Fatalf("a password link sent to the old email: got to %q, want an error", r.location)
	}
	logIn(t, s.handler, "new@example.com", testPassword)
}
