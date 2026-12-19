package web

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"paperwait/internal/builder"
	"paperwait/internal/builder/fetch"
	"paperwait/internal/builder/schedule"
	"paperwait/internal/manage/opml"
	"paperwait/internal/reader"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/store"

	"golang.org/x/crypto/bcrypt"
)

// testServer is the whole web UI, with the builder behind it, and an
// account signed in to it.
type testServer struct {
	handler http.Handler
	Builder *builder.Builder
	st      *store.Store // the signed-in account's part of the store
	session string       // its session cookie
}

// testPassword is the password of the account a testServer is signed in to.
const testPassword = "pw"

// Handler is the web UI as the signed-in account sees it: requests without
// a session cookie get the account's.
func (s *testServer) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("paperwait_session"); err != nil {
			r.AddCookie(&http.Cookie{Name: "paperwait_session", Value: s.session})
		}
		s.handler.ServeHTTP(w, r)
	})
}

// setPassword gives the account a password, hashed quickly for tests.
func setPassword(t *testing.T, st *store.Store, account int64, pw string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPassword(context.Background(), account, hash, ""); err != nil {
		t.Fatal(err)
	}
}

// logIn signs in to the web UI h, returning the session cookie.
func logIn(t *testing.T, h http.Handler, email, pw string) string {
	t.Helper()
	r, session := as(t, h, "POST", "/login", "", url.Values{"email": {email}, "password": {pw}})
	if session == "" {
		t.Fatalf("logging in as %s: got %d to %q, no session", email, r.code, r.location)
	}
	return session
}

// sourceByURL finds the feed's source with url.
func (s *testServer) sourceByURL(_ *http.Request, f store.Feed, url string) (store.Source, error) {
	srcs, err := s.st.ListSources(context.Background(), f.ID)
	for _, src := range srcs {
		if src.URL == url {
			return src, err
		}
	}
	return store.Source{}, store.ErrNotFound
}

func newServer(t *testing.T) (*testServer, *store.Store) {
	t.Helper()
	s, st, _ := newServerAt(t, filepath.Join(t.TempDir(), "test.db"))
	return s, st
}

// newServerAt is newServer with its database at path, and another
// connection to it for tests to change what the store doesn't let them.
func newServerAt(t *testing.T, path string) (*testServer, *store.Store, *sql.DB) {
	t.Helper()
	st, err := openAccount(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log}
	p.Fetcher.Client = http.DefaultClient // the servers tests fetch from are on this machine, which New's client won't connect to
	s := &testServer{handler: Handler(st, p, nil, nil, log), Builder: p, st: st}
	setPassword(t, st, st.Account(), testPassword)
	s.session = logIn(t, s.handler, "me@example.com", testPassword)
	return s, st, db
}

// rssServer serves a one-item RSS feed at /<name>.xml whose item is titled "<name> story".
func rssServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".xml")
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>%s blog</title><link>https://example.com/%[1]s/</link>
			<item><title>%s story</title><link>https://example.com/%s</link><guid>%s-1</guid><pubDate>%s</pubDate></item>
			</channel></rss>`, name, name, name, name, time.Now().Format(time.RFC1123Z))
	}))
	t.Cleanup(srv.Close)
	return srv
}

type response struct {
	code     int
	body     string
	location string
}

func do(t *testing.T, h http.Handler, req *http.Request) response {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return response{rec.Code, rec.Body.String(), rec.Header().Get("Location")}
}

func get(t *testing.T, h http.Handler, path string) response {
	return do(t, h, httptest.NewRequest("GET", path, nil))
}

func post(t *testing.T, h http.Handler, path string, form url.Values) response {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return do(t, h, req)
}

// postFile posts a multipart form with fields plus an "opml" file (if opml is non-empty).
func postFile(t *testing.T, h http.Handler, path string, fields url.Values, opml string) response {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, vs := range fields {
		for _, v := range vs {
			mw.WriteField(k, v)
		}
	}
	if opml != "" {
		fw, _ := mw.CreateFormFile("opml", "subs.opml")
		io.WriteString(fw, opml)
	}
	mw.Close()
	req := httptest.NewRequest("POST", path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return do(t, h, req)
}

// formError returns the error shown on a re-rendered form, unescaped.
func formError(r response) string {
	_, rest, ok := strings.Cut(r.body, `<p class="error"`)
	if !ok {
		return ""
	}
	_, rest, _ = strings.Cut(rest, ">")
	msg, _, _ := strings.Cut(rest, "</p>")
	return html.UnescapeString(msg)
}

// message returns the notice or error carried by a redirect.
// parent is the parent named above a page's heading, as text, or "" for none.
func parent(r response) string {
	_, rest, ok := strings.Cut(r.body, `class="kicker"`)
	if !ok {
		return ""
	}
	_, rest, _ = strings.Cut(rest, ">")
	line, _, _ := strings.Cut(rest, "\n")
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(line, " ")
	return strings.Join(strings.Fields(html.UnescapeString(text)), " ")
}

func message(r response) string {
	u, _ := url.Parse(r.location)
	q := u.Query()
	return q.Get("msg") + q.Get("err")
}

func TestEditions(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	if r := get(t, h, "/editions"); r.code != 200 || !strings.Contains(r.body, "No editions yet") {
		t.Errorf("empty index: code=%d body=%q", r.code, r.body)
	}

	f, _ := st.CreateFeed(ctx, "Morning <Post>", "0 6 * * *")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, f.ID)
	path := "/feeds/" + itoa(f.ID)
	day := 24 * time.Hour
	last := schedule.Prev(f.Schedule, "UTC", time.Now().Add(time.Second))
	end := func(back int) time.Time { return last.Add(-time.Duration(back) * day) }
	at := func(back int) string { return path + "/editions/" + end(back).UTC().Format("2006-01-02T15:04Z") }
	if r := get(t, h, path+"/latest"); !strings.HasPrefix(message(r), "No edition with stories in the past year. The next comes out ") {
		t.Errorf("latest of a feed without stories: %q", message(r))
	}
	if r := get(t, h, path+"/editions"); !strings.Contains(r.body, "No editions yet") {
		t.Errorf("editions of a feed without stories: %s", r.body)
	}

	// Stories from the latest block and the one two before it.
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "0", Title: "latest story", Link: "https://example.com/0", PublishedAt: end(0).Add(-2 * time.Hour)},
		{GUID: "2", Title: "oldest story", Link: "https://example.com/2", PublishedAt: end(2).Add(-2 * time.Hour)},
	})

	// Every feed, opening its latest edition.
	r := get(t, h, "/editions")
	if r.code != 200 || !strings.Contains(r.body, `href="`+at(0)+`"`) || !strings.Contains(r.body, "Morning &lt;Post&gt;") {
		t.Errorf("index: code=%d body=%q", r.code, r.body)
	}
	if r := get(t, h, path+"/latest"); r.location != at(0) {
		t.Errorf("latest: %q, want %q", r.location, at(0))
	}
	// The feed's editions go back to its oldest story, alike.
	r = get(t, h, path+"/editions")
	for _, back := range []int{0, 1, 2} {
		if !strings.Contains(r.body, `href="`+at(back)+`"`) {
			t.Errorf("the feed's editions should include %s", at(back))
		}
	}
	if strings.Contains(r.body, at(3)) || strings.Contains(r.body, "latest story") || strings.Contains(r.body, "/delete") {
		t.Errorf("the feed's editions: %s", r.body)
	}
	if !strings.Contains(r.body, "Editions are kept for a year") {
		t.Error("the feed's editions should say how long they're kept")
	}

	// An edition is rendered from the stories, with links either side to the
	// nearest editions with something in them: older skips the empty one.
	r = get(t, h, at(0))
	if r.code != 200 || !strings.Contains(r.body, "latest story") || !strings.Contains(r.body, `href="`+at(2)+`" rel="prev"`) ||
		strings.Contains(r.body, `rel="next"`) || !strings.Contains(r.body, `href="`+path+`/editions"`) {
		t.Errorf("latest edition: code=%d %s", r.code, r.body)
	}
	// The links are arrows in the date line, their dates marked help, so the
	// Help and labels setting can leave just the arrows.
	if !strings.Contains(r.body, `rel="prev" aria-label="Older edition: `) || !strings.Contains(r.body, `">←<span class="help"> `) ||
		!strings.Contains(r.body, `<nav class="dateline steps" aria-label="Editions">`) {
		t.Errorf("the links either side should be arrows in the date line: %s", r.body)
	}
	// It's drawn in the site's own page, with the nav. Its parent is in the
	// masthead: the feed's name goes to its editions.
	if !strings.Contains(r.body, `href="/settings"`) || strings.Count(r.body, "<html") != 1 || parent(r) != "" ||
		!strings.Contains(r.body, `<h1><a href="`+path+`/editions" rel="up">Morning &lt;Post&gt;</a></h1>`) {
		t.Errorf("latest edition's page: %s", r.body)
	}
	// The feed's editions are a list of their own, with no parent, opened
	// from the ⋯ menu on every feed's latest.
	if r := get(t, h, path+"/editions"); parent(r) != "" {
		t.Errorf("the feed's editions have a parent: %q", parent(r))
	}
	if r := get(t, h, "/editions"); !strings.Contains(r.body, `<a class="pin" href="`+path+`/editions" aria-label="All editions"`) {
		t.Errorf("the index should link to the feed's editions: %s", r.body)
	} else if !strings.Contains(r.body, `<a class="pin" href="`+path+`" aria-label="Go to feed"`) {
		t.Errorf("the index should link to the feed's page: %s", r.body)
	}
	if r := get(t, h, at(1)); !strings.Contains(r.body, "Nothing came in for this edition.") {
		t.Errorf("empty edition: %s", r.body)
	}
	// It shows the feed as it is now: a section added since shows at once.
	news, _ := st.CreateSection(ctx, f.ID, "News")
	st.MoveSource(ctx, f.ID, srcs[0].ID, news.ID, 0)
	if r := get(t, h, at(0)); !strings.Contains(r.body, `data-toc>
  <h2 class="section">News</h2>`) {
		t.Errorf("the edition should show the new section: %s", r.body)
	}
	// Its headings are plain, as in the email: there are no pages of one
	// section's stories. Each story names its source in its meta line.
	if r := get(t, h, at(0)); !strings.Contains(r.body, `<h2 class="section">News</h2>`) || !strings.Contains(r.body, `<p class="meta">Wire · `) {
		t.Errorf("the edition's headings shouldn't link, and stories should name their source: %s", r.body)
	}
	// Newer skips the empty edition too, and an empty one links to both sides.
	if r := get(t, h, at(2)); !strings.Contains(r.body, `href="`+at(0)+`" rel="next"`) || strings.Contains(r.body, `rel="prev"`) {
		t.Errorf("newer should skip the empty block: %s", r.body)
	}
	if r := get(t, h, at(1)); !strings.Contains(r.body, `href="`+at(2)+`" rel="prev"`) || !strings.Contains(r.body, `href="`+at(0)+`" rel="next"`) {
		t.Errorf("the empty edition's links: %s", r.body)
	}

	for _, p := range []string{"/nope", "/feeds/999", "/feeds/abc", "/editions/1", at(3), at(-1), path + "/editions/x",
		at(0) + "/sources/" + itoa(srcs[0].ID), at(0) + "/sections/" + itoa(news.ID),
		path + "/editions/" + end(0).Add(time.Hour).UTC().Format("2006-01-02T15:04Z")} {
		if r := get(t, h, p); r.code != 404 {
			t.Errorf("%s: code=%d, want 404", p, r.code)
		}
	}

	// A deleted feed's editions go with it.
	post(t, h, path+"/delete", nil)
	if r := get(t, h, "/editions"); strings.Contains(r.body, "Morning") {
		t.Errorf("a deleted feed's editions should go: %s", r.body)
	}
}

// The sidebar of an edition, and of the lists of editions, lists every
// feed's latest edition, the newest first and otherwise in the feeds page's
// order, marking the feed being read.
// feedWithEditions makes a feed with a source and a story in its latest
// edition and in the one two days before, returning the latest's end.
func feedWithEditions(t *testing.T, st *store.Store, name, sched string) (store.Feed, time.Time) {
	t.Helper()
	ctx := context.Background()
	f, err := st.CreateFeed(ctx, name, sched)
	if err != nil {
		t.Fatal(err)
	}
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/" + name, Title: name})
	srcs, _ := st.ListSources(ctx, f.ID)
	last := schedule.Prev(f.Schedule, "UTC", time.Now().Add(time.Second))
	for i, end := range []time.Time{last, last.Add(-48 * time.Hour)} {
		st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: itoa(int64(i)), Title: name + " story",
			Link: "https://example.com/" + name + itoa(int64(i)), PublishedAt: end.Add(-time.Minute)}})
	}
	return f, last
}

// editionPath is the address of the feed's edition ending at end.
func editionPath(f store.Feed, end time.Time) string {
	return "/feeds/" + itoa(f.ID) + "/editions/" + end.UTC().Format("2006-01-02T15:04Z")
}

func TestEditionSidebar(t *testing.T) {
	s, st := newServer(t)
	h := s.Handler()
	feed := func(name, sched string) (store.Feed, time.Time) { return feedWithEditions(t, st, name, sched) }
	path := editionPath
	// Two feeds coming out together, in the Feeds page's order, and one on another schedule.
	b, bLast := feed("Bravo", "0 0 * * *")
	a, aLast := feed("Alpha", "0 0 * * *")
	c, cLast := feed("Charlie", "0 12 * * *")
	together := `
    <a href="` + path(b, bLast) + `" class="here-page">Bravo</a>
    <a href="` + path(a, aLast) + `">Alpha</a>`
	charlie := `
    <a href="` + path(c, cLast) + `">Charlie</a>`
	want := `<nav class="subpages" data-toc-pages hidden>` + together + charlie + "\n  </nav>"
	if cLast.After(aLast) {
		want = `<nav class="subpages" data-toc-pages hidden>` + charlie + together + "\n  </nav>"
	}
	if r := get(t, h, path(b, bLast)); !strings.Contains(r.body, want) {
		t.Errorf("latest edition's sidebar: want %s in %s", want, r.body)
	}
	// So does the list of a feed's editions; every feed's latest marks none.
	if r := get(t, h, "/feeds/"+itoa(b.ID)+"/editions"); !strings.Contains(r.body, want) {
		t.Errorf("the feed's editions' sidebar: want %s in %s", want, r.body)
	}
	if r := get(t, h, "/editions"); !strings.Contains(r.body, strings.Replace(want, ` class="here-page"`, "", 1)) {
		t.Errorf("every feed's latest's sidebar: %s", r.body)
	}
	// An older edition still lists every feed's latest, without its own date.
	older := bLast.Add(-48 * time.Hour)
	r := get(t, h, path(b, older))
	if !strings.Contains(r.body, `<nav class="subpages" data-toc-pages hidden>`) || strings.Contains(r.body, "data-date") ||
		!strings.Contains(r.body, `<a href="`+path(b, bLast)+`" class="here-page">Bravo</a>`) {
		t.Errorf("older edition's sidebar: %s", r.body)
	}
}

// The Feeds page's rows can be dragged to reorder them, ticked to delete
// them, and have a ⋯ menu.
func TestFeedsPage(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	a, _ := st.CreateFeed(ctx, "Alpha", "0 6 * * *")
	b, _ := st.CreateFeed(ctx, "Bravo", "0 6 * * *")
	c, _ := st.CreateFeed(ctx, "Charlie", "0 6 * * *")
	id := func(f store.Feed) string { return itoa(f.ID) }
	r := get(t, h, "/feeds")
	for _, want := range []string{
		`<div class="outline" data-move="/feeds/move">`,
		`<li class="row" data-item="` + id(a) + `" id="feed-` + id(a) + `">`,
		`<input type="checkbox" name="feed" value="` + id(a) + `" form="ticked"`,
		`<a class="pin" href="/feeds/` + id(a) + `/settings" aria-label="Settings"`,
		`action="/feeds/` + id(a) + `/delete"`,
		`action="/feeds/ticked" id="ticked"`,
	} {
		if !strings.Contains(r.body, want) {
			t.Errorf("the Feeds page should have %s", want)
		}
	}
	// Reading a feed's editions is the Editions page's job, so its menu has
	// none of them.
	for _, unwanted := range []string{"/feeds/" + id(a) + "/latest", "/feeds/" + id(a) + "/editions"} {
		if strings.Contains(r.body, unwanted) {
			t.Errorf("the Feeds page shouldn't link to %s", unwanted)
		}
	}
	order := func() string {
		body := get(t, h, "/feeds").body
		ia, ib, ic := strings.Index(body, ">Alpha<"), strings.Index(body, ">Bravo<"), strings.Index(body, ">Charlie<")
		switch {
		case ia < 0 || ib < 0 || ic < 0:
			return "missing"
		case ic < ia && ia < ib:
			return "CAB"
		case ia < ib && ib < ic:
			return "ABC"
		}
		return "other"
	}
	if r := post(t, h, "/feeds/move", url.Values{"item": {id(c)}, "before": {id(a)}}); r.code != 204 || order() != "CAB" {
		t.Errorf("moving Charlie first: code=%d order=%s", r.code, order())
	}
	if r := post(t, h, "/feeds/move", url.Values{"item": {id(c)}, "before": {"999"}}); r.code != 409 || order() != "CAB" {
		t.Errorf("moving before a missing feed: code=%d order=%s", r.code, order())
	}
	if r := post(t, h, "/feeds/move", url.Values{"item": {id(c)}}); r.code != 204 || order() != "ABC" {
		t.Errorf("moving Charlie last: code=%d order=%s", r.code, order())
	}
	// Every page under Feeds lists the feeds in the sidebar, in their
	// order, marking the one a page about a feed is about.
	st.AddSource(ctx, b.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, b.ID)
	side := func(here store.Feed) string {
		var links []string
		for _, f := range []store.Feed{a, b, c} {
			mark := ""
			if f.ID == here.ID {
				mark = ` class="here-page"`
			}
			links = append(links, `<a href="/feeds/`+id(f)+`"`+mark+`>`+f.Name+`</a>`)
		}
		return `<nav class="subpages" data-toc-pages hidden>
    ` + strings.Join(links, "\n    ") + "\n  </nav>"
	}
	for page, here := range map[string]store.Feed{
		"/feeds": {}, "/feeds/failing": {}, "/feeds/new": {},
		"/feeds/" + id(b): b, "/feeds/" + id(b) + "/settings": b, "/feeds/" + id(b) + "/sources/new": b,
		"/feeds/" + id(b) + "/sources/" + itoa(srcs[0].ID): b,
	} {
		if r := get(t, h, page); !strings.Contains(r.body, side(here)) {
			t.Errorf("%s: want %s in %s", page, side(here), r.body)
		}
	}
	if r := get(t, h, "/saved"); strings.Contains(r.body, `<nav class="subpages"`) {
		t.Errorf("Saved shouldn't list pages: %s", r.body)
	}

	// Ticked feeds are deleted.
	if r := post(t, h, "/feeds/ticked", nil); message(r) != "Select the feeds to delete first." {
		t.Errorf("deleting none: %q", message(r))
	}
	if r := post(t, h, "/feeds/ticked", url.Values{"feed": {id(a), id(c)}}); message(r) != "Deleted Alpha, Charlie." || r.location[:6] != "/feeds" {
		t.Errorf("deleting ticked: %q %q", message(r), r.location)
	}
	if feeds, _ := st.ListFeeds(ctx); len(feeds) != 1 || feeds[0].ID != b.ID {
		t.Errorf("after deleting ticked: %+v", feeds)
	}
}

func TestSavedStories(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	if r := get(t, h, "/saved"); r.code != 200 || !strings.Contains(r.body, "Nothing saved yet") {
		t.Errorf("empty saved page: code=%d %s", r.code, r.body)
	}
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, f.ID)
	last := schedule.Prev(f.Schedule, "UTC", time.Now().Add(time.Second))
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "1", Title: "keeper", Link: "https://example.com/1", Author: "Ann", PublishedAt: last.Add(-time.Hour)},
	})
	items, _ := st.PeriodItems(ctx, f.ID, store.Period{End: last})
	id := itoa(items[0].ID)
	edition := "/feeds/" + itoa(f.ID) + "/editions/" + last.UTC().Format("2006-01-02T15:04Z")
	save := "/stories/" + id + "/save?" + url.Values{"back": {edition}}.Encode()

	// Each story in an edition has Save, pinned to start with, which comes
	// back to it. Once it's saved, Save opens its folder menu, and says
	// where it is: just "Saved" while there's only the default folder.
	saveButton := `<form class="folders" method="post" data-swap action="` + html.EscapeString(save) + `">` + "\n" +
		`  <button class="pin" aria-label="Save"`
	// state is where the edition says the story is saved; "" if it isn't.
	state := func(body string) string {
		_, rest, ok := strings.Cut(body, `<details class="menu" data-dialog="keeper"><summary class="pin on" aria-label="`)
		label, _, _ := strings.Cut(rest, `"`)
		return map[bool]string{true: label}[ok]
	}
	isSaved := func(body string) bool { return state(body) != "" }
	if r := get(t, h, edition); !strings.Contains(r.body, saveButton) || isSaved(r.body) {
		t.Errorf("the edition should have a Save button: %s", r.body)
	}
	if r := post(t, h, save, url.Values{"saved": {"1"}}); r.location != edition+"#story-"+id {
		t.Errorf("save: code=%d location=%q", r.code, r.location)
	}
	post(t, h, save, url.Values{"saved": {"1"}}) // saving again changes nothing
	if r := get(t, h, edition); state(r.body) != "Saved" || strings.Contains(r.body, saveButton) ||
		strings.Contains(r.body, `<span class="act-note">`) || !strings.Contains(r.body, `</svg></summary><div class="items">`+"\n"+
		`<form class="folders" method="post" data-swap action="`+html.EscapeString(save)+`">`) {
		t.Errorf("the edition should show it's saved: %s", r.body)
	}
	r := get(t, h, "/saved")
	if strings.Count(r.body, ">keeper</a>") != 1 || !strings.Contains(r.body, "Wire · Ann · ") {
		t.Errorf("saved page: %s", r.body)
	}
	// Unsaving from the edition, and saving again.
	post(t, h, save, url.Values{"saved": {"0"}})
	if r := get(t, h, "/saved"); strings.Contains(r.body, "keeper") {
		t.Errorf("unsaved story still listed: %s", r.body)
	}
	post(t, h, save, url.Values{"saved": {"1"}})

	// It's saved in every feed with a copy of its source, and only once.
	other, _ := st.CreateFeed(ctx, "Evening", "0 6 * * *")
	if _, err := st.CopySources(ctx, f.ID, other.ID, nil); err != nil {
		t.Fatal(err)
	}
	copied, _ := st.PeriodItems(ctx, other.ID, store.Period{End: last})
	if len(copied) != 1 || copied[0].ID == items[0].ID {
		t.Fatalf("copied stories = %+v", copied)
	}
	copyID := itoa(copied[0].ID)
	otherEdition := "/feeds/" + itoa(other.ID) + "/editions/" + schedule.Prev(other.Schedule, "UTC", time.Now().Add(time.Second)).UTC().Format("2006-01-02T15:04Z")
	if r := get(t, h, otherEdition); state(r.body) != "Saved" {
		t.Errorf("the copy should show it's saved: %s", r.body)
	}
	post(t, h, "/stories/"+copyID+"/save", url.Values{"saved": {"1"}})
	if r := get(t, h, "/saved"); strings.Count(r.body, ">keeper</a>") != 1 {
		t.Errorf("saving the copy should keep one: %s", r.body)
	}
	// Unsaving the copy unsaves it everywhere.
	post(t, h, "/stories/"+copyID+"/save", url.Values{"saved": {"0"}})
	if r := get(t, h, edition); isSaved(r.body) {
		t.Errorf("unsaving the copy should unsave the original: %s", r.body)
	}
	post(t, h, save, url.Values{"saved": {"1"}})

	// Filing it in a folder from the edition, which can save it too.
	post(t, h, save, url.Values{"saved": {"0"}})
	if r := post(t, h, save, url.Values{"folder": {" Reading "}}); r.location != edition+"#story-"+id {
		t.Errorf("file: code=%d location=%q", r.code, r.location)
	}
	if r := get(t, h, edition); state(r.body) != "Saved in Reading" || !strings.Contains(r.body, `<span class="act-note">Reading</span>`) ||
		!strings.Contains(r.body, `value="Reading" aria-pressed="true">Reading</button>`) ||
		!strings.Contains(r.body, `value="Unsorted" aria-pressed="false">Unsorted</button>`) || strings.Contains(r.body, ">None</button>") {
		t.Errorf("the edition should show its folder: %s", r.body)
	}
	// Unpinned, Save is a line in the story's ⋯ menu saying the same, and
	// the story's meta line says it too, so it shows without opening the menu.
	post(t, h, "/settings", url.Values{"pinned": {""}})
	if r := get(t, h, edition); isSaved(r.body) || !strings.Contains(r.body, " · Saved in Reading</p>") ||
		!strings.Contains(r.body, `<details class="sub" data-dialog="keeper"><summary>Saved in Reading</summary>`) {
		t.Errorf("unpinned, the edition should show its folder in the menu and meta line: %s", r.body)
	}
	post(t, h, "/settings", url.Values{"pinned": {"save"}})
	if r := get(t, h, edition); strings.Contains(r.body, " · Saved") {
		t.Errorf("pinned, Save should say where it is instead of the meta line: %s", r.body)
	}

	// With Choose a folder when saving on, saving a story with a press of
	// Save comes back with its folder menu open; saving it into a folder, or
	// saving it again, doesn't.
	post(t, h, "/settings", url.Values{"pick_folder": {"on"}})
	post(t, h, save, url.Values{"saved": {"0"}})
	if r, want := post(t, h, save, nil), edition+"?pick="+id+"#story-"+id; r.location != want {
		t.Errorf("save with the picker: location=%q, want %q", r.location, want)
	}
	if r := get(t, h, edition+"?pick="+id); !strings.Contains(r.body, `<details class="menu" data-dialog="keeper" open><summary class="pin on"`) {
		t.Errorf("the edition should open the story's folder menu: %s", r.body)
	}
	if r := get(t, h, edition); strings.Contains(r.body, `data-dialog="keeper" open`) {
		t.Errorf("only the story just saved should open its menu: %s", r.body)
	}
	if r := post(t, h, save, nil); r.location != edition+"#story-"+id {
		t.Errorf("saving again shouldn't open the menu: location=%q", r.location)
	}
	post(t, h, save, url.Values{"saved": {"0"}})
	if r := post(t, h, save, url.Values{"folder": {"Reading"}}); r.location != edition+"#story-"+id {
		t.Errorf("saving into a folder shouldn't open the menu: location=%q", r.location)
	}
	post(t, h, "/settings", url.Values{"pick_folder": {"off"}})
	if r := get(t, h, "/saved"); !strings.Contains(r.body, "<h2>Reading</h2>") {
		t.Errorf("the saved page should show its folder: %s", r.body)
	}
	post(t, h, save, url.Values{"saved": {"1"}})        // saving again keeps its folder
	post(t, h, save, url.Values{"folder": {"reading"}}) // which is named ignoring case
	if folders, _ := st.FolderNames(ctx); !slices.Equal(folders, []string{"Unsorted", "Reading"}) {
		t.Errorf("folders = %q", folders)
	}
	if saved, _ := st.ListSaved(ctx); len(saved) != 1 || saved[0].Folder != "Reading" {
		t.Errorf("saved = %+v", saved)
	}
	post(t, h, save, url.Values{"folder": {""}})
	if folders, _ := st.FolderNames(ctx); !slices.Equal(folders, []string{"Unsorted", "Reading"}) {
		t.Errorf("an emptied folder should stay: %q", folders)
	}
	if r := get(t, h, "/saved"); !strings.Contains(r.body, "<h2>Reading</h2>") || !strings.Contains(r.body, "Nothing here yet.") {
		t.Errorf("the saved page should show the empty folder: %s", r.body)
	}
	post(t, h, "/feeds/"+itoa(other.ID)+"/delete", nil)

	// A saved story outlives its feed.
	post(t, h, "/feeds/"+itoa(f.ID)+"/delete", nil)
	r = get(t, h, "/saved")
	if !strings.Contains(r.body, `href="https://example.com/1">keeper</a>`) {
		t.Fatalf("a saved story should outlive its feed: %s", r.body)
	}
	saved, _ := st.ListSaved(ctx)
	if len(saved) != 1 {
		t.Fatalf("saved = %+v", saved)
	}
	// Moving it to a folder from the Saved page, and out again.
	sid := itoa(saved[0].ID)
	if r := post(t, h, "/saved/"+sid+"/folder", url.Values{"folder": {"Later"}}); r.location != "/saved#saved-"+sid {
		t.Errorf("move: code=%d location=%q", r.code, r.location)
	}
	if r := get(t, h, "/saved"); !strings.Contains(r.body, "<h2>Later</h2>") ||
		!strings.Contains(r.body, `action="/saved/`+sid+`/folder"`) {
		t.Errorf("moved story: %s", r.body)
	}
	post(t, h, "/saved/"+sid+"/folder", url.Values{"folder": {"unsorted"}})
	if saved, _ := st.ListSaved(ctx); saved[0].Folder != "Unsorted" {
		t.Errorf("story moved to the default folder: %+v", saved)
	}

	// Making, renaming and deleting folders on the Saved page.
	if r := post(t, h, "/saved/folders", url.Values{"name": {" Empty one "}}); !strings.HasPrefix(r.location, "/saved#folder-") {
		t.Errorf("new folder: code=%d location=%q", r.code, r.location)
	}
	if r := post(t, h, "/saved/folders", url.Values{"name": {"  "}}); !strings.Contains(r.location, "err=") {
		t.Errorf("unnamed folder: location=%q", r.location)
	}
	// New folders go last.
	folders, _ := st.ListFolders(ctx)
	if names, _ := st.FolderNames(ctx); !slices.Equal(names, []string{"Unsorted", "Reading", "Later", "Empty one"}) || !folders[0].Default {
		t.Fatalf("folders = %+v", folders)
	}
	later, unsorted := itoa(folders[2].ID), itoa(folders[0].ID)
	post(t, h, "/saved/"+sid+"/folder", url.Values{"folder": {"Later"}})
	if r := post(t, h, "/saved/folders/"+later+"/rename", url.Values{"name": {"READING"}}); !strings.Contains(r.location, "err=") {
		t.Errorf("renaming to another folder's name: location=%q", r.location)
	}
	if r := post(t, h, "/saved/folders/"+later+"/rename", url.Values{"name": {"Archive"}}); r.location != "/saved#folder-"+later {
		t.Errorf("rename: code=%d location=%q", r.code, r.location)
	}
	if saved, _ := st.ListSaved(ctx); saved[0].Folder != "Archive" {
		t.Errorf("a renamed folder's stories should go with it: %+v", saved)
	}
	if r := post(t, h, "/saved/folders/999/rename", url.Values{"name": {"x"}}); r.code != 404 {
		t.Errorf("renaming a missing folder: code=%d", r.code)
	}
	if r := post(t, h, "/saved/folders/"+later+"/delete", nil); r.location != "/saved" {
		t.Errorf("delete folder: code=%d location=%q", r.code, r.location)
	}
	if saved, _ := st.ListSaved(ctx); len(saved) != 1 || saved[0].Folder != "Unsorted" {
		t.Errorf("a deleted folder's stories should go in the default: %+v", saved)
	}
	if names, _ := st.FolderNames(ctx); !slices.Equal(names, []string{"Unsorted", "Reading", "Empty one"}) {
		t.Errorf("folders after delete = %q", names)
	}
	// The default folder can be renamed and moved, but not deleted.
	if r := post(t, h, "/saved/folders/"+unsorted+"/delete", nil); r.code != 404 {
		t.Errorf("deleting the default folder: code=%d", r.code)
	}
	if r := get(t, h, "/saved"); strings.Count(r.body, `<span class="act-name">Delete</span>`) != 2 || !strings.Contains(r.body, "<h2>Unsorted</h2>") {
		t.Errorf("every folder but the default should offer Delete: %s", r.body)
	}
	// Deleting a folder asks first; removing saved stories, an everyday step, doesn't.
	if r := get(t, h, "/saved"); !strings.Contains(r.body, `onsubmit="return confirm(&#34;Delete the Reading folder? Its stories move to Unsorted.&#34;)"`) ||
		strings.Contains(r.body, "confirm('Remove") {
		t.Errorf("deleting a folder should ask, and removing ticked stories not: %s", r.body)
	}
	post(t, h, "/saved/folders/"+unsorted+"/rename", url.Values{"name": {"Inbox"}})
	if r := post(t, h, "/saved/folders/"+unsorted+"/move", url.Values{"dir": {"down"}}); r.location != "/saved#folder-"+unsorted {
		t.Errorf("move folder: code=%d location=%q", r.code, r.location)
	}
	post(t, h, "/saved/folders/"+unsorted+"/move", url.Values{"dir": {"down"}})
	post(t, h, "/saved/folders/"+unsorted+"/move", url.Values{"dir": {"down"}}) // already last
	if names, _ := st.FolderNames(ctx); !slices.Equal(names, []string{"Reading", "Empty one", "Inbox"}) {
		t.Errorf("folders after moving = %q", names)
	}
	if saved, _ := st.ListSaved(ctx); saved[0].Folder != "Inbox" {
		t.Errorf("the renamed default should keep its stories: %+v", saved)
	}
	if r := post(t, h, "/saved/folders/999/move", url.Values{"dir": {"up"}}); r.code != 404 {
		t.Errorf("moving a missing folder: code=%d", r.code)
	}
	if r := post(t, h, "/saved/999/folder", url.Values{"folder": {"x"}}); r.code != 404 {
		t.Errorf("moving a missing story: code=%d", r.code)
	}
	if r := post(t, h, "/saved/"+itoa(saved[0].ID)+"/remove", nil); r.location != "/saved" {
		t.Errorf("remove: code=%d location=%q", r.code, r.location)
	}
	if r := get(t, h, "/saved"); strings.Contains(r.body, ">keeper</a>") || !strings.Contains(r.body, "<h2>Reading</h2>") {
		t.Errorf("removed story still listed, or its folders gone: %s", r.body)
	}

	if r := post(t, h, "/stories/999/save", url.Values{"saved": {"1"}}); r.code != 404 {
		t.Errorf("saving a missing story: code=%d", r.code)
	}
	if r := post(t, h, "/stories/x/save", nil); r.code != 404 {
		t.Errorf("saving a bad ID: code=%d", r.code)
	}
	// It only goes back to a page of this site.
	for _, back := range []string{"https://evil.example/", "//evil.example/", `/\evil.example`} {
		if r := post(t, h, "/stories/999/save?"+url.Values{"back": {back}}.Encode(), url.Values{"saved": {"0"}}); r.location != "/saved#story-999" {
			t.Errorf("back=%q: location=%q", back, r.location)
		}
	}
}

func TestSavedOrder(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	ids := map[string]string{}
	for _, name := range []string{"a", "b", "c"} {
		id, err := st.SaveLink(ctx, store.SavedLink{Link: "https://example.com/" + name, Title: name, Site: "Ex"})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = itoa(id)
	}
	order := func() string {
		saved, _ := st.ListSaved(ctx)
		var out string
		for _, v := range saved {
			out += v.Title
		}
		return out
	}
	// Each story saved goes first.
	if got := order(); got != "cba" {
		t.Errorf("saved in order %q, want cba", got)
	}
	folders, _ := st.ListFolders(ctx)
	unsorted := itoa(folders[0].ID)
	page := get(t, h, "/saved").body
	for _, want := range []string{`data-move="/saved/move"`, `<ul class="rows" data-group="` + unsorted + `"><li class="row" data-item="` + ids["c"] + `"`,
		`<input type="checkbox" name="story" value="` + ids["a"] + `" form="ticked"`, `<form method="post" data-swap action="/saved/ticked" id="ticked"`} {
		if !strings.Contains(page, want) {
			t.Errorf("saved page should contain %q", want)
		}
	}

	// Dragging puts a story before another, or at the end of its folder.
	if r := post(t, h, "/saved/move", url.Values{"item": {ids["a"]}, "group": {unsorted}, "before": {ids["c"]}}); r.code != http.StatusNoContent {
		t.Fatalf("move: code %d %s", r.code, r.body)
	}
	if got := order(); got != "acb" {
		t.Errorf("after move: %q, want acb", got)
	}
	later, _ := st.MakeFolder(ctx, "Later")
	if r := post(t, h, "/saved/move", url.Values{"item": {ids["c"]}, "group": {itoa(later.ID)}}); r.code != http.StatusNoContent {
		t.Fatalf("move to Later: code %d %s", r.code, r.body)
	}
	if saved, _ := st.ListSaved(ctx); saved[2].Title != "c" || saved[2].Folder != "Later" {
		t.Errorf("c should be in Later: %+v", saved)
	}
	for _, tc := range []struct {
		form url.Values
		code int
	}{
		{url.Values{"item": {"x"}, "group": {unsorted}}, http.StatusBadRequest},
		{url.Values{"item": {ids["a"]}}, http.StatusBadRequest},
		{url.Values{"item": {"999"}, "group": {unsorted}}, http.StatusConflict},
		{url.Values{"item": {ids["a"]}, "group": {"999"}}, http.StatusConflict},
		{url.Values{"item": {ids["a"]}, "group": {unsorted}, "before": {ids["c"]}}, http.StatusConflict}, // c isn't in Unsorted
	} {
		if r := post(t, h, "/saved/move", tc.form); r.code != tc.code {
			t.Errorf("%v: code %d, want %d", tc.form, r.code, tc.code)
		}
	}

	// The ticked stories move to a folder, first there, or are removed.
	if r := post(t, h, "/saved/ticked", url.Values{"action": {"move"}, "folder": {"Later"}}); message(r) != "Select the stories to move first." {
		t.Errorf("nothing ticked: %q", message(r))
	}
	if r := post(t, h, "/saved/ticked", url.Values{"story": {ids["b"]}, "action": {"move"}, "folder": {"Later"}}); r.location != "/saved" {
		t.Errorf("move ticked: code=%d location=%q", r.code, r.location)
	}
	if saved, _ := st.ListSaved(ctx); order() != "bac" || saved[0].Folder != "Later" || saved[2].Folder != "Later" {
		t.Errorf("b should be first in Later: %+v", saved)
	}
	post(t, h, "/saved/ticked", url.Values{"story": {ids["a"], ids["c"]}, "action": {"remove"}})
	if got := order(); got != "b" {
		t.Errorf("after removing a and c: %q", got)
	}
}

func TestFeedLifecycle(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	rss := rssServer(t)

	// The new-feed page.
	if r := get(t, h, "/feeds/new"); r.code != 200 || !strings.Contains(r.body, "Create feed") ||
		!strings.Contains(r.body, `value="daily" class="timed" checked`) {
		t.Errorf("new feed page: code=%d", r.code)
	}

	// Create a feed with sources from an OPML file.
	opml := fmt.Sprintf(`<opml version="2.0"><body><outline text="Tech">
		<outline text="A" xmlUrl="%s/a.xml"/></outline></body></opml>`, rss.URL)
	r := postFile(t, h, "/feeds", url.Values{"name": {"Morning"}, "frequency": {"daily"}, "time": {"06:00"}}, opml)
	f, err := st.GetFeed(ctx, "Morning")
	if err != nil {
		t.Fatalf("create: %v (response %+v)", err, r)
	}
	if f.Schedule != "0 6 * * *" {
		t.Errorf("created schedule = %q", f.Schedule)
	}
	path := "/feeds/" + itoa(f.ID)
	if r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, path) || message(r) != "Created Morning. Imported 1 new sources." {
		t.Errorf("create: %+v", r)
	}
	// What an import adds is fetched straight away.
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 1 || srcs[0].LastFetchedAt.IsZero() {
		t.Errorf("imported sources should be fetched: %+v", srcs)
	}

	// Rejected forms come back with the problem and what was typed.
	for _, tt := range []struct {
		fields url.Values
		opml   string
		want   string
	}{
		{url.Values{"name": {"Morning"}}, "", `There's already a feed called "Morning".`},
		{url.Values{"name": {" "}}, "", "A feed needs a name."},
		{url.Values{"name": {"Bad"}, "frequency": {"custom"}, "cron": {"every day"}}, "", "Invalid schedule"},
		{url.Values{"name": {"Bad"}, "frequency": {"weekly"}, "time": {"06:00"}}, "", "Pick at least one day of the week."},
		{url.Values{"name": {"Bad"}}, "not xml", "isn't valid OPML"},
	} {
		r := postFile(t, h, "/feeds", tt.fields, tt.opml)
		if r.code != http.StatusUnprocessableEntity || !strings.Contains(formError(r), tt.want) {
			t.Errorf("%v: code=%d error=%q, want %q", tt.fields, r.code, formError(r), tt.want)
		}
	}
	if _, err := st.GetFeed(ctx, "Bad"); err == nil {
		t.Error("a rejected form should not create a feed")
	}
	r = postFile(t, h, "/feeds", url.Values{"name": {"Kept"}, "frequency": {"monthly"}, "time": {"08:15"}}, "")
	for _, want := range []string{`name="name" value="Kept"`, `value="monthly" class="timed" checked`,
		`name="time" value="08:15"`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("re-shown form should contain %q", want)
		}
	}

	// Feeds list and feed page.
	if r := get(t, h, "/feeds"); !strings.Contains(r.body, `href="`+path+`"`) || !strings.Contains(r.body, "Daily at 06:00 · next ") {
		t.Errorf("feeds page: %s", r.body)
	}
	if r := get(t, h, path); r.code != 200 || !strings.Contains(r.body, rss.URL+"/a.xml") || !strings.Contains(r.body, path+"/settings") {
		t.Errorf("feed page: code=%d", r.code)
	}

	// Edit: rename, reschedule, and import more sources in one go.
	other, _ := st.CreateFeed(ctx, "Evening", "")
	if r := postFile(t, h, path, url.Values{"name": {"Evening"}}, ""); !strings.Contains(formError(r), "already a feed") {
		t.Errorf("rename onto another feed: %q", formError(r))
	}
	st.DeleteFeed(ctx, other.ID)
	r = postFile(t, h, path, url.Values{"name": {"Breakfast"}, "frequency": {"weekly"}, "time": {"07:30"}, "weekday": {"3", "1"},
		"monthday": {"15"}, "cron": {"ignored"}}, opml)
	if r.location != path+"/settings?msg=Saved.+Imported+0+new+sources+%281+already+present%29." {
		t.Errorf("edit: %+v", r)
	}
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Name != "Breakfast" || got.Schedule != "30 7 * * 1,3" {
		t.Errorf("edit not saved: %+v", got)
	}
	edit := get(t, h, path+"/settings").body
	for _, want := range []string{
		`name="name" value="Breakfast"`,
		`value="weekly" class="timed" checked`,
		`name="weekday" value="1" checked`,
		`name="weekday" value="3" checked`,
		`name="time" value="07:30"`,
		"Now: Every Mon, Wed at 07:30. Coming up (UTC)",
		`action="` + path + `/delete"`,
	} {
		if !strings.Contains(edit, want) {
			t.Errorf("settings page should contain %q", want)
		}
	}
	if strings.Contains(edit, `name="weekday" value="2" checked`) {
		t.Error("Tuesday should not be checked")
	}
	if strings.Contains(edit, `name="timezone"`) {
		t.Error("a feed's schedule runs in the account's time zone, so its form has none")
	}
	postFile(t, h, path, url.Values{"name": {"Morning"}, "frequency": {"daily"}, "time": {"05:15"}}, "")
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Name != "Morning" || got.Schedule != "15 5 * * *" {
		t.Errorf("daily not saved: %+v", got)
	}
	// Without a frequency or time, a feed comes out daily at 06:00.
	postFile(t, h, path, url.Values{"name": {"Morning"}}, "")
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Schedule != "0 6 * * *" {
		t.Errorf("no frequency: %+v", got)
	}
	if r := get(t, h, "/feeds/999/settings"); r.code != 404 {
		t.Errorf("edit missing feed: %d", r.code)
	}

	// Sources are added on their own page, and fetched straight away.
	if r := post(t, h, path+"/sources", url.Values{"url": {"javascript:alert(1)"}}); !strings.Contains(formError(r), "isn't a web address") {
		t.Errorf("bad url: %q", formError(r))
	}
	if r := post(t, h, path+"/sources", url.Values{"url": {rss.URL + "/b.xml"}}); message(r) != "Added b blog (1 new story)." {
		t.Errorf("add source: %q", message(r))
	}
	// A link that doesn't load is still added, and says it failed.
	if r := post(t, h, path+"/sources", url.Values{"url": {rss.URL + "/missing"}}); !strings.Contains(message(r), "fetching it failed") {
		t.Errorf("broken source: %q", message(r))
	}
	if r := get(t, h, path); !strings.Contains(r.body, "b blog") || !strings.Contains(r.body, "404 Not Found") {
		t.Error("feed page should show the fetched title and the failure")
	}
	missing, _ := s.sourceByURL(httptest.NewRequest("GET", "/", nil), f, rss.URL+"/missing")
	post(t, h, path+"/sources/"+itoa(missing.ID)+"/delete", nil)
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 2 {
		t.Errorf("want 2 sources, got %d", len(srcs))
	}

	// There's no fetching by hand.
	for _, p := range []string{path + "/fetch", "/fetch"} {
		if r := post(t, h, p, nil); r.code != http.StatusNotFound && r.code != http.StatusMethodNotAllowed {
			t.Errorf("%s: code=%d", p, r.code)
		}
	}
	// Its stories so far are in a block that hasn't ended yet.
	if r := get(t, h, path+"/latest"); !strings.HasPrefix(message(r), "No edition with stories in the past year. The next comes out ") {
		t.Errorf("latest edition of a new feed: %q", r.location)
	}

	// Delete.
	if r := post(t, h, path+"/delete", nil); r.location != "/feeds?msg=Deleted+Morning." {
		t.Errorf("delete: %q", r.location)
	}
	if r := get(t, h, path); r.code != 404 {
		t.Errorf("deleted feed page: %d", r.code)
	}
}

func TestRejectsCrossSitePosts(t *testing.T) {
	s, st := newServer(t)
	req := httptest.NewRequest("POST", "/feeds", strings.NewReader("name=Evil"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if r := do(t, s.Handler(), req); r.code != http.StatusForbidden {
		t.Errorf("cross-site post: code=%d, want 403", r.code)
	}
	if _, err := st.GetFeed(context.Background(), "Evil"); err == nil {
		t.Error("cross-site post created a feed")
	}
}

func TestFlashMessagesAreEscaped(t *testing.T) {
	s, _ := newServer(t)
	r := get(t, s.Handler(), "/feeds?err="+url.QueryEscape("<script>x</script>"))
	if strings.Contains(r.body, "<script>x") || !strings.Contains(r.body, "&lt;script&gt;x") {
		t.Error("messages from the query string must be escaped")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestSourcePage(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	rss := rssServer(t)
	a, b, c := rss.URL+"/a.xml", rss.URL+"/b.xml", rss.URL+"/c.xml"
	f, _ := st.CreateFeed(ctx, "F", "")
	st.CreateSection(ctx, f.ID, "News")
	local, _ := st.CreateSection(ctx, f.ID, "News – Local")
	path := "/feeds/" + itoa(f.ID)

	// The feed page links to adding a source, at the top or in a section.
	feedPage := get(t, h, path).body
	for _, want := range []string{`href="` + path + `/sources/new">+ Add source</a>`,
		`href="` + path + `/sources/new?section=` + itoa(local.ID) + `"`} {
		if !strings.Contains(feedPage, want) {
			t.Errorf("feed page should contain %q", want)
		}
	}
	newPage := get(t, h, path+"/sources/new?section="+itoa(local.ID)).body
	for _, want := range []string{`<h1>Add a source</h1>`, `action="` + path + `/sources"`,
		`<option value="` + itoa(local.ID) + `" selected>News – Local</option>`, `placeholder="Every story"`, "Add source</button>"} {
		if !strings.Contains(newPage, want) {
			t.Errorf("new source page should contain %q", want)
		}
	}
	if strings.Contains(newPage, "Delete source") {
		t.Error("a new source has nothing to delete")
	}

	// Problems come back on the form with what was typed.
	for _, tt := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"title": {"Kept"}}, "A source needs a link."},
		{url.Values{"url": {"not a url"}}, `"not a url" isn't a web address`},
		{url.Values{"url": {a}, "site": {"ftp://x"}}, `The website "ftp://x" should start with http://`},
		{url.Values{"url": {a}, "max_per_source": {"0"}}, "Stories per edition should be a whole number"},
		{url.Values{"url": {a}, "section": {"999"}}, "That section no longer exists."},
	} {
		r := post(t, h, path+"/sources", tt.form)
		if r.code != http.StatusUnprocessableEntity || !strings.Contains(formError(r), tt.want) {
			t.Errorf("%v: code=%d error=%q, want %q", tt.form, r.code, formError(r), tt.want)
		}
	}
	if r := post(t, h, path+"/sources", url.Values{"title": {"Kept"}}); !strings.Contains(r.body, `name="title" value="Kept"`) {
		t.Error("a rejected form should keep what was typed")
	}
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 0 {
		t.Fatalf("rejected forms added sources: %+v", srcs)
	}

	// Adding fetches the source and opens its page.
	r := post(t, h, path+"/sources", url.Values{"url": {a}, "section": {itoa(local.ID)}, "max_per_source": {"3"}})
	srcs, _ := st.ListSources(ctx, f.ID)
	if len(srcs) != 1 || r.location != path+"/sources/"+itoa(srcs[0].ID)+"?msg=Added+a+blog+%281+new+story%29." {
		t.Fatalf("add: %+v, sources %+v", r, srcs)
	}
	if g := srcs[0]; g.SectionName != "News – Local" || g.MaxPerSource != 3 || g.FeedTitle != "a blog" || g.Title != "a blog" || g.SiteURL != "https://example.com/a/" {
		t.Errorf("added: %+v", g)
	}
	if r := post(t, h, path+"/sources", url.Values{"url": {a}}); formError(r) != "That source is already in this feed." {
		t.Errorf("duplicate: %q", formError(r))
	}
	st.AddSource(ctx, f.ID, store.SourceFields{URL: b})
	srcs, _ = st.ListSources(ctx, f.ID)
	ka := itoa(srcs[0].ID)

	// Each source on the feed page has its own page.
	if feedPage := get(t, h, path).body; !strings.Contains(feedPage, `<li class="row" data-item="`+ka+`" id="source-`+ka+`">`) ||
		!strings.Contains(feedPage, `<a class="rowlink grow" href="`+path+`/sources/`+ka+`">`) || strings.Contains(feedPage, "/sources/remove") {
		t.Error("feed page should link each source to its page, with no Remove")
	}
	// A source's page names its feed above its heading.
	edit := get(t, h, path+"/sources/"+ka).body
	if c := parent(response{body: edit}); c != f.Name || !strings.Contains(edit, `<a href="`+path+`" rel="up">`+f.Name+`</a>`) {
		t.Errorf("source page's parent: %q", c)
	}
	for _, want := range []string{`<h1>a blog</h1>`, `name="url" value="` + a + `"`, `placeholder="a blog"`,
		`name="max_per_source" value="3"`, `action="` + path + `/sources/` + ka + `/delete"`, "Fetched "} {
		if !strings.Contains(edit, want) {
			t.Errorf("source page should contain %q", want)
		}
	}
	if r := get(t, h, path+"/sources/999"); r.code != 404 {
		t.Errorf("missing source: %d", r.code)
	}
	other, _ := st.CreateFeed(ctx, "Other", "")
	if r := get(t, h, "/feeds/"+itoa(other.ID)+"/sources/"+ka); r.code != 404 {
		t.Errorf("another feed's source: %d", r.code)
	}

	// Saving without a new address doesn't fetch; a new address does.
	r = post(t, h, path+"/sources/"+ka, url.Values{"url": {a}, "title": {"Alpha"}})
	if message(r) != "Saved Alpha." || !strings.HasPrefix(r.location, path+"/sources/"+ka+"?") {
		t.Errorf("save: %q %s", message(r), r.location)
	}
	if g, _ := s.sourceByURL(httptest.NewRequest("GET", "/", nil), f, a); g.Title != "Alpha" || g.SectionName != "General" || g.MaxPerSource != 0 {
		t.Errorf("saved: %+v", g)
	}
	// A name left empty is filled from the feed's title.
	post(t, h, path+"/sources/"+ka, url.Values{"url": {a}})
	if g, _ := s.sourceByURL(httptest.NewRequest("GET", "/", nil), f, a); g.Title != "a blog" {
		t.Errorf("saved without a name: %+v", g)
	}
	post(t, h, path+"/sources/"+ka, url.Values{"url": {a}, "title": {"Alpha"}})
	if r := post(t, h, path+"/sources/"+ka, url.Values{"url": {b}}); formError(r) != "Another source in this feed already has that feed URL." {
		t.Errorf("clash: %q", formError(r))
	}
	if r := post(t, h, path+"/sources/"+ka, url.Values{"url": {c}, "title": {"Alpha"}}); message(r) != "Saved Alpha (1 new story)." {
		t.Errorf("new address: %q", message(r))
	}
	if g, _ := s.sourceByURL(httptest.NewRequest("GET", "/", nil), f, c); g.FeedTitle != "c blog" {
		t.Errorf("new address should be fetched: %+v", g)
	}
	// A new address with the name left empty is named from its feed once fetched.
	post(t, h, path+"/sources/"+ka, url.Values{"url": {a}})
	if g, _ := s.sourceByURL(httptest.NewRequest("GET", "/", nil), f, a); g.Title != "a blog" {
		t.Errorf("new address without a name: %+v", g)
	}
	post(t, h, path+"/sources/"+ka, url.Values{"url": {c}, "title": {"Alpha"}})

	// Delete.
	if r := post(t, h, path+"/sources/"+ka+"/delete", nil); message(r) != "Deleted Alpha." || !strings.HasPrefix(r.location, path+"?") {
		t.Errorf("delete: %q %s", message(r), r.location)
	}
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 1 || srcs[0].URL != b {
		t.Errorf("after delete: %+v", srcs)
	}

	// The feed's settings page exports its sources as OPML.
	if page := get(t, h, path+"/settings").body; !strings.Contains(page, `href="`+path+`/opml">Export</a>`) {
		t.Error("settings page should offer OPML export")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path+"/opml", nil))
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="f.opml"` {
		t.Errorf("Content-Disposition = %q", cd)
	}
	doc, err := opml.Parse(rec.Body)
	if err != nil || doc.Body.Count() != 1 || len(doc.Body.Subs) != 0 || len(doc.Body.Folders) != 3 ||
		doc.Body.Folders[0].Title != "General" || doc.Body.Folders[0].Subs[0].URL != b || doc.Body.Folders[2].Title != "News – Local" {
		t.Errorf("opml export: %+v %v", doc, err)
	}
}

func TestSectionsCRUD(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "F", "")
	path := "/feeds/" + itoa(f.ID)
	// Without the section it starts with, to work with these alone.
	if secs, _ := st.ListSections(ctx, f.ID); len(secs) == 1 {
		st.DeleteSection(ctx, f.ID, secs[0].ID)
	}
	ids := func() map[string]int64 {
		secs, _ := st.ListSections(ctx, f.ID)
		out := map[string]int64{}
		for _, sec := range secs {
			out[sec.Name] = sec.ID
		}
		return out
	}

	r := post(t, h, path+"/sections", url.Values{"name": {" Tech "}})
	if message(r) != "Added section Tech." || !strings.HasSuffix(r.location, "#section-"+itoa(ids()["Tech"])) {
		t.Errorf("create: %q -> %s", message(r), r.location)
	}
	tech := ids()["Tech"]
	post(t, h, path+"/sections", url.Values{"name": {"Go"}})
	post(t, h, path+"/sections", url.Values{"name": {"News"}})
	golang, news := ids()["Go"], ids()["News"]
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://go/feed", Title: "Go Blog", SectionID: golang})

	for _, tt := range []struct {
		path string
		form url.Values
		want string
	}{
		{"/sections", url.Values{"name": {""}}, "A section needs a name."},
		{"/sections", url.Values{"name": {"tech"}}, `There's already a section called "tech".`},
		{"/sections/" + itoa(golang), url.Values{"name": {"News"}}, `There's already a section called "News".`},
	} {
		if r := post(t, h, path+tt.path, tt.form); !strings.HasPrefix(message(r), tt.want) {
			t.Errorf("%s %v: got %q, want %q", tt.path, tt.form, message(r), tt.want)
		}
	}

	// The feed page shows the sections, with each one's controls; sections
	// don't go inside others.
	page := get(t, h, path).body
	for _, want := range []string{
		`id="section-` + itoa(tech) + `"`,
		`<h3 class="grow">Go <span class="meta count">· 1 source</span></h3>`,
		`Its sources stay in the feed, moved to Tech.`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("feed page should contain %q", want)
		}
	}
	if strings.Contains(page, `name="parent"`) {
		t.Error("the feed page shouldn't offer putting a section inside another")
	}

	// Rename Go, reorder, then delete it and News.
	if r := post(t, h, path+"/sections/"+itoa(golang), url.Values{"name": {"Golang"}}); message(r) != "Saved section Golang." {
		t.Errorf("rename: %q", message(r))
	}
	if srcs, _ := st.ListSources(ctx, f.ID); srcs[0].SectionName != "Golang" {
		t.Errorf("after rename: %q", srcs[0].SectionName)
	}
	post(t, h, path+"/sections/"+itoa(news)+"/move", url.Values{"dir": {"up"}})
	post(t, h, path+"/sections/"+itoa(news)+"/move", url.Values{"dir": {"up"}})
	if secs, _ := st.ListSections(ctx, f.ID); secs[0].Name != "News" {
		t.Errorf("News should be first: %+v", secs)
	}
	if r := post(t, h, path+"/sections/"+itoa(golang)+"/delete", nil); message(r) != "Deleted section Golang." {
		t.Errorf("delete: %q", message(r))
	}
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 1 || srcs[0].SectionName != "News" {
		t.Errorf("source should move to News: %+v", srcs)
	}
	if r := post(t, h, path+"/sections/"+itoa(news)+"/delete", nil); message(r) != "Deleted section News." {
		t.Errorf("delete: %q", message(r))
	}
	// A section's sources go to the first other one.
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 1 || srcs[0].SectionName != "Tech" {
		t.Errorf("source should move to Tech: %+v", srcs)
	}
	if got := ids(); len(got) != 1 || got["Tech"] == 0 {
		t.Errorf("only Tech should be left: %v", got)
	}
	if page := get(t, h, path).body; !strings.Contains(page, "It&#39;s the feed&#39;s only section") {
		t.Error("the only section should say it can't be deleted while it has sources")
	}
	if r := post(t, h, path+"/sections/"+itoa(tech)+"/delete", nil); !strings.HasPrefix(message(r), "Tech is the feed's only section.") {
		t.Errorf("deleting the only section with sources: %q", message(r))
	}
	if got := ids(); len(got) != 1 {
		t.Errorf("the only section should stay: %v", got)
	}

	// Another feed's sections aren't reachable through this one.
	other, _ := st.CreateFeed(ctx, "Other", "")
	if r := post(t, h, "/feeds/"+itoa(other.ID)+"/sections/"+itoa(tech)+"/delete", nil); r.code != http.StatusNotFound {
		t.Errorf("cross-feed delete: code %d", r.code)
	}
}

func TestMoveSource(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "F", "")
	news, _ := st.CreateSection(ctx, f.ID, "News")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://b", SectionID: news.ID})
	srcs, _ := st.ListSources(ctx, f.ID)
	a, b := itoa(srcs[0].ID), itoa(srcs[1].ID)
	path := "/feeds/" + itoa(f.ID)

	general := itoa(srcs[0].SectionID) // where a source given no section goes
	page := get(t, h, path).body
	for _, want := range []string{`data-move="` + path + `/sources/move"`, `<ul class="rows" data-group="` + general + `"><li class="row" data-item="` + a + `" id="source-` + a + `">`,
		`<ul class="rows" data-group="` + itoa(news.ID) + `">`, `aria-label="Move http://a"`} {
		if !strings.Contains(page, want) {
			t.Errorf("feed page should contain %q", want)
		}
	}

	if r := post(t, h, path+"/sources/move", url.Values{"item": {a}, "group": {itoa(news.ID)}, "before": {b}}); r.code != http.StatusNoContent {
		t.Fatalf("move: code %d %s", r.code, r.body)
	}
	if got, _ := st.ListSources(ctx, f.ID); got[0].URL != "http://a" || got[0].SectionID != news.ID || got[1].URL != "http://b" {
		t.Errorf("after move: %+v", got)
	}
	// Each source's menu offers the sections, its own marked; choosing one
	// puts it at the end there and goes back to it.
	if !strings.Contains(page, `<button name="group" value="`+itoa(news.ID)+`" aria-pressed="false">News</button>`) ||
		!strings.Contains(page, `<button name="group" value="`+general+`" aria-pressed="true">`) {
		t.Error("a source's menu should offer the sections")
	}
	if r := post(t, h, path+"/sources/move", url.Values{"item": {b}, "group": {general}, "back": {"feed"}}); r.location != path+"#source-"+b {
		t.Errorf("move from the menu: code %d location %q", r.code, r.location)
	}
	post(t, h, path+"/sources/move", url.Values{"item": {b}, "group": {itoa(news.ID)}})
	// General's list is empty now, but still there to drop into.
	if page := get(t, h, path).body; !strings.Contains(page, `<ul class="rows" data-group="`+general+`"></ul>`) {
		t.Error("an empty list should still be rendered, with no whitespace")
	}
	for _, tt := range []struct {
		form url.Values
		code int
	}{
		{url.Values{"item": {"x"}}, http.StatusBadRequest},
		{url.Values{"item": {a}, "before": {"x"}}, http.StatusBadRequest},
		{url.Values{"item": {"999"}}, http.StatusConflict},
		{url.Values{"item": {a}, "before": {b}}, http.StatusConflict}, // b isn't in General
	} {
		if r := post(t, h, path+"/sources/move", tt.form); r.code != tt.code {
			t.Errorf("%v: code %d, want %d", tt.form, r.code, tt.code)
		}
	}
}

func TestSortOrder(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "F", "")
	st.CreateSection(ctx, f.ID, "Zed")
	st.CreateSection(ctx, f.ID, "Alpha")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://b", Title: "Bravo"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a", Title: "Able"})
	path := "/feeds/" + itoa(f.ID)
	save := func(sources, sections string) response {
		return postFile(t, h, path, url.Values{"name": {"F"}, "frequency": {"daily"},
			"sort_sources": {sources}, "sort_sections": {sections}}, "")
	}
	// before reports whether a comes before b on the feed page.
	before := func(page, a, b string) bool {
		i, j := strings.Index(page, a), strings.Index(page, b)
		return i >= 0 && j >= 0 && i < j
	}

	page := get(t, h, path).body
	if !before(page, "Bravo", "Able") || !before(page, "<h3 class=\"grow\">Zed", "<h3 class=\"grow\">Alpha") {
		t.Error("sources and sections should start as arranged")
	}
	if !strings.Contains(page, "data-move=") || !strings.Contains(page, `<span class="act-name">Move up</span>`) {
		t.Error("as arranged, sources can be dragged and sections moved")
	}

	if r := save("name", "name"); r.code != http.StatusSeeOther {
		t.Fatalf("save: code %d %s", r.code, formError(r))
	}
	if form := get(t, h, path+"/settings").body; strings.Count(form, `value="name" selected`) != 2 {
		t.Error("the settings form should show both orders as A–Z")
	}
	page = get(t, h, path).body
	if !before(page, "Able", "Bravo") || !before(page, "<h3 class=\"grow\">Alpha", "<h3 class=\"grow\">Zed") {
		t.Error("sources and sections should be A–Z")
	}
	if strings.Contains(page, "data-move=") || strings.Contains(page, `<span class="act-name">Move up</span>`) {
		t.Error("kept A–Z, sources can't be dragged nor sections moved")
	}
	if !strings.Contains(page, "Sources are kept sorted.") {
		t.Error("the page should say why sources can't be dragged")
	}

	if r := save("", ""); r.code != http.StatusSeeOther {
		t.Fatalf("save: code %d %s", r.code, formError(r))
	}
	if page := get(t, h, path).body; !before(page, "Bravo", "Able") {
		t.Error("going back to as arranged should restore the order")
	}
	if r := save("newest", ""); r.code != http.StatusUnprocessableEntity || !strings.Contains(formError(r), "no order called") {
		t.Errorf("unknown order: code %d, error %q", r.code, formError(r))
	}
}

func TestStoryLimits(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	// Only sources cap their stories: there's no number for every section.
	if page := get(t, h, "/settings").body; strings.Contains(page, "max_per_section") {
		t.Error("settings page shouldn't have a cap per section")
	}

	postFile(t, h, "/feeds", url.Values{"name": {"F"}, "frequency": {"daily"}}, "")
	f, err := st.GetFeed(ctx, "F")
	if err != nil {
		t.Fatal(err)
	}
	path := "/feeds/" + itoa(f.ID)
	if settings := get(t, h, path+"/settings").body; strings.Contains(settings, "max_per_source") {
		t.Error("feeds have no number of their own")
	}
	rss := rssServer(t)
	post(t, h, path+"/sources", url.Values{"url": {rss.URL + "/a.xml"}, "max_per_source": {"2"}})
	post(t, h, path+"/sources", url.Values{"url": {rss.URL + "/b.xml"}})
	srcs, _ := st.ListSources(ctx, f.ID)
	if len(srcs) != 2 || srcs[0].MaxPerSource != 2 || srcs[1].MaxPerSource != 0 {
		t.Fatalf("sources: %+v", srcs)
	}
	if page := get(t, h, path+"/sources/"+itoa(srcs[1].ID)).body; !strings.Contains(page, `placeholder="Every story"`) ||
		strings.Contains(page, "its section shows") {
		t.Error("source page should say it's uncapped, and give no section cap")
	}
	feedPage := get(t, h, path).body
	if !strings.Contains(feedPage, "up to 2 per edition") || strings.Contains(feedPage, "per section") {
		t.Error("feed page should give the source's cap, and no section cap")
	}
}

// postConfig uploads a configuration file to the settings page.
func postConfig(t *testing.T, h http.Handler, body string) response {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if body != "" {
		fw, _ := mw.CreateFormFile("config", "paperwait.json")
		io.WriteString(fw, body)
	}
	mw.Close()
	req := httptest.NewRequest("POST", "/account/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return do(t, h, req)
}

func TestConfigFile(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a/feed", Title: "A"})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/account/export", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="paperwait-`) ||
		!strings.Contains(rec.Body.String(), `"url": "http://a/feed"`) {
		t.Fatalf("export: %d %v\n%s", rec.Code, rec.Header(), rec.Body)
	}
	exported := rec.Body.String()

	// "Export settings only" leaves the feeds out, and importing it says so.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/account/export?part=settings", nil))
	settingsOnly := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="paperwait-settings-`) ||
		!strings.Contains(settingsOnly, `"settings"`) || !strings.Contains(settingsOnly, `"name": "Hide YouTube Shorts"`) ||
		strings.Contains(settingsOnly, `"feeds"`) || strings.Contains(settingsOnly, "http://a/feed") {
		t.Errorf("settings-only export: %d %v\n%s", rec.Code, rec.Header(), settingsOnly)
	}
	if r := postConfig(t, h, settingsOnly); message(r) != "Imported: settings, color and CSS themes and filters; the file has no feeds." {
		t.Errorf("settings-only import: %q", message(r))
	}

	// A field it doesn't know, such as one since removed, is ignored, with a
	// warning at the bottom of the page; the rest is imported.
	r := postConfig(t, h, `{"version": 1, "settings": {"breadcrumbs": "back", "maxPerSection": 4, "clock": "12"}}`)
	defer post(t, h, "/settings", url.Values{"clock": {"24"}})
	if set, _ := st.GetSettings(ctx); !strings.HasPrefix(message(r), "Imported:") || set.Clock != "12" {
		t.Errorf("import with an unknown field: %q", message(r))
	}
	if page := get(t, h, r.location).body; !strings.Contains(page, `<p class="warning">This file has fields Paperwait doesn&#39;t recognize, such as &#34;breadcrumbs&#34;.`) ||
		strings.Index(page, `class="warning"`) < strings.Index(page, `id="config"`) {
		t.Errorf("the warning should show at the bottom: %s", page)
	}

	if r := postConfig(t, h, ""); message(r) != "Choose a configuration file to import." {
		t.Errorf("no file: %q", message(r))
	}
	if r := postConfig(t, h, `{"version": 1, "feeds": [{"name": "Morning", "schedule": "bad"}]}`); !strings.HasPrefix(message(r), "Nothing was imported. Feed \"Morning\":") {
		t.Errorf("bad file: %q", message(r))
	}
	if f, _ := st.GetFeed(ctx, "Morning"); f.Schedule != "0 6 * * *" {
		t.Error("a rejected file changed the feed")
	}

	// Re-importing the export into a new feed name adds a copy alongside.
	copied := strings.Replace(exported, `"name": "Morning"`, `"name": "Copy"`, 1)
	r = postConfig(t, h, copied)
	if message(r) != "Imported: 1 feed added, 0 updated; 1 source added, 0 updated." || !strings.HasSuffix(r.location, "#config") {
		t.Errorf("import: %q -> %s", message(r), r.location)
	}
	c, err := st.GetFeed(ctx, "Copy")
	if srcs, _ := st.ListSources(ctx, c.ID); err != nil || c.Schedule != "0 6 * * *" || len(srcs) != 1 || srcs[0].Title != "A" {
		t.Errorf("copy: %+v %+v %v", c, srcs, err)
	}
	// Only the sources the import added are fetched.
	m, _ := st.GetFeed(ctx, "Morning")
	if srcs, _ := st.ListSources(ctx, c.ID); len(srcs) != 1 || srcs[0].LastFetchedAt.IsZero() {
		t.Errorf("the copy's source should be fetched: %+v", srcs)
	}
	if srcs, _ := st.ListSources(ctx, m.ID); len(srcs) != 1 || !srcs[0].LastFetchedAt.IsZero() {
		t.Errorf("the original's source shouldn't be: %+v", srcs)
	}
	settingsPage, accountPage := get(t, h, "/settings").body, get(t, h, "/account").body
	// Backing up and restoring each have their own label, so the Exports
	// don't read as part of the file to restore from.
	if !strings.Contains(accountPage, `<label>Back up</label>
  <div class="inline wraps">
    <a class="button secondary" href="/account/export">Export everything</a>
    <a class="button secondary" href="/account/export?part=settings">Export settings only</a>
  </div>`) || !strings.Contains(accountPage, `data-picker="Choose file">
      <button data-apply data-busy="Importing…">Import</button>
    </div>`) {
		t.Error("the Account page should offer both Exports under Back up, and Import beside its file picker")
	}
	// With JavaScript, file inputs become buttons, each under a label saying
	// what kind of file it takes. Where Import sends the file, the button
	// that picks it says Choose file; for CSS, Import loads the file into the
	// box, to be applied with the other settings.
	for _, want := range []string{
		`<section id="config" data-toc>`, `<h2>Backup and restore</h2>`,
		`<label for="config-file">Restore from a backup (.json)</label>`,
		`id="config-file" name="config" accept=".json,application/json" required
             data-picker="Choose file">`,
	} {
		if !strings.Contains(accountPage, want) {
			t.Errorf("the Account page should contain %q", want)
		}
	}
	for _, want := range []string{
		`<label for="scheme-file">Color theme file</label>`,
		`id="scheme-file" name="scheme" accept=".yaml,.yml,application/yaml,text/yaml" required
             data-picker="Choose file" form="theme-file">
      <button data-apply data-busy="Importing…" form="theme-file">Import</button>`,
		`<label for="design-file">CSS theme file</label>`,
		`id="design-file" name="design" accept=".css,text/css" required
             data-picker="Choose file" form="design-import">
      <button data-apply data-busy="Importing…" form="design-import">Import</button>`,
	} {
		if !strings.Contains(settingsPage, want) {
			t.Errorf("settings page should contain %q", want)
		}
	}
	feedPath := "/feeds/" + itoa(f.ID)
	if page := get(t, h, feedPath+"/settings").body; !strings.Contains(page, `<label for="opml">OPML file (optional)</label>`) ||
		!strings.Contains(page, `data-picker="Choose file"
             data-chosen="{file} will be imported when you save.">
    </div>`) || !strings.Contains(page, `<label>Export sources</label>
    <div class="inline">
      <a class="button secondary" href="`+feedPath+`/opml">Export</a>`) {
		t.Error("feed settings should offer Choose file for OPML, and Export under its own label")
	}
	if page := get(t, h, "/feeds/new").body; !strings.Contains(page, `will be imported when you create the feed.`) {
		t.Error("a new feed's OPML import happens when it's created")
	}
	if n := strings.Count(settingsPage, `>Apply</button>`); n != 1 {
		t.Errorf("settings page has %d Apply buttons, want 1, for every setting at once", n)
	}
	// No picker uses its old wording.
	for _, path := range []string{"/settings", feedPath + "/settings", "/feeds/new"} {
		page := get(t, h, path).body
		for _, old := range []string{"Choose file…", "Load file…", "Import theme…", "Import…", "Save CSS", "Save theme", "Save settings", "data-submit"} {
			if strings.Contains(page, old) {
				t.Errorf("%s still says %q", path, old)
			}
		}
	}
	for _, path := range []string{"/settings", feedPath, feedPath + "/settings", "/feeds/new"} {
		if page := get(t, h, path).body; strings.Contains(page, "Download") {
			t.Errorf("%s still says Download", path)
		}
	}
	if page := get(t, h, "/feeds/new").body; strings.Contains(page, "/opml\">Export") {
		t.Error("a new feed has nothing to export")
	}
}

const testScheme = `scheme: "Night Owl"
author: "Owl"
base00: "011627"
base01: "0b2942"
base02: "234d70"
base03: "637777"
base04: "5f7e97"
base05: "d6deeb"
base06: "c5e4fd"
base07: "ffffff"
base08: "ef5350"
base09: "f78c6c"
base0A: "c5e478"
base0B: "22da6e"
base0C: "21c7a8"
base0D: "82aaff"
base0E: "c792ea"
base0F: "ff5874"
`

// postUpload posts a multipart form with fields and one file.
func postUpload(t *testing.T, h http.Handler, path string, fields url.Values, field, name, body string) response {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, vs := range fields {
		for _, v := range vs {
			mw.WriteField(k, v)
		}
	}
	if body != "" {
		fw, _ := mw.CreateFormFile(field, name)
		io.WriteString(fw, body)
	}
	mw.Close()
	req := httptest.NewRequest("POST", path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return do(t, h, req)
}

func TestThemes(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	// By default every page follows the system: Light, or Dark if it prefers.
	page := get(t, h, "/feeds").body
	if !strings.Contains(page, "<style>:root { color-scheme: light; --page: #f4f1ea;") ||
		!strings.Contains(page, "@media (prefers-color-scheme: dark) { :root { color-scheme: dark;") {
		t.Errorf("default theme CSS missing:\n%.600s", page)
	}
	settings := get(t, h, "/settings").body
	for _, want := range []string{`name="theme" value="auto" checked`, `value="light" >`, `value="dracula" >`,
		`<i style="background: #282a36"></i>`, `:root[data-preview="dracula"]`} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings page should contain %q", want)
		}
	}

	if r := post(t, h, "/settings", url.Values{"theme": {"dracula"}}); message(r) != "Settings applied." {
		t.Errorf("choose: %q", message(r))
	}
	if page := get(t, h, "/editions").body; !strings.Contains(page, "<style>:root { color-scheme: dark; --page: #21222c;") || strings.Contains(page, "@media (prefers") {
		t.Error("pages should use Dracula")
	}
	if r := post(t, h, "/settings", url.Values{"theme": {"nope"}}); message(r) != "That theme no longer exists." {
		t.Errorf("unknown theme: %q", message(r))
	}

	// Every page is told the settings its script follows.
	if page := get(t, h, "/editions").body; !strings.Contains(page, `<html lang="en" data-help="show" data-handles="show" data-backdrop="dim">`) {
		t.Error("pages should know the help and handles settings")
	}

	// Help text shows until hidden; the pages mark it, and hide it by the
	// attribute, while warnings stay.
	if page := get(t, h, "/feeds/new").body; !strings.Contains(page, `<p class="hint help">Every edition can be read here.`) {
		t.Error("help text should be marked")
	}
	if r := post(t, h, "/settings", url.Values{"help": {"hide"}}); message(r) != "Settings applied." {
		t.Errorf("help: %q", message(r))
	}
	if page := get(t, h, "/settings").body; !strings.Contains(page, `data-help="hide"`) || !strings.Contains(page, `value="hide" checked`) ||
		!strings.Contains(page, `<p class="hint">A CSS theme can hide or disguise parts of the site`) {
		t.Error("settings should show help text hidden, but not the CSS warning")
	}
	if r := post(t, h, "/settings", url.Values{"help": {"some"}}); message(r) != `Choose "Show" or "Hide".` {
		t.Errorf("unknown help: %q", message(r))
	}

	// The site's address opens Editions until another home page is chosen.
	if r := get(t, h, "/"); r.code != http.StatusSeeOther || r.location != "/editions" {
		t.Errorf("home: %d %q", r.code, r.location)
	}
	if r := post(t, h, "/settings", url.Values{"home": {"filters"}}); message(r) != "Settings applied." {
		t.Errorf("home page: %q", message(r))
	}
	if r := get(t, h, "/"); r.code != http.StatusSeeOther || r.location != "/settings/filters" {
		t.Errorf("home after choosing Filters: %d %q", r.code, r.location)
	}
	if page := get(t, h, "/settings").body; !strings.Contains(page, `value="filters" checked`) {
		t.Error("settings should show Filters as the home page")
	}
	if r := post(t, h, "/settings", url.Values{"home": {"add"}}); message(r) != `Choose "Editions", "Saved", "Feeds", "Filters", "Settings" or a pinned feed.` {
		t.Errorf("unknown home page: %q", message(r))
	}

	// Dates and times show as chosen, including a schedule's time of day.
	st.CreateFeed(ctx, "Evening", "30 18 * * *")
	if page := get(t, h, "/feeds").body; !strings.Contains(page, "Daily at 18:30") {
		t.Error("the feeds page should show times on the 24-hour clock by default")
	}
	if r := post(t, h, "/settings", url.Values{"date_order": {"dmy"}, "clock": {"12"}}); message(r) != "Settings applied." {
		t.Errorf("dates: %q", message(r))
	}
	if page := get(t, h, "/feeds").body; !strings.Contains(page, "Daily at 6:30 PM") {
		t.Error("the feeds page should show times on the 12-hour clock")
	}
	if page := get(t, h, "/settings").body; !strings.Contains(page, `value="dmy" checked`) || !strings.Contains(page, `value="12" checked`) {
		t.Error("settings should show day first and 12-hour chosen")
	}
	if r := post(t, h, "/settings", url.Values{"date_order": {"myd"}, "clock": {"12"}}); message(r) != "Choose Month first, Day first or Year first." {
		t.Errorf("unknown date order: %q", message(r))
	}
	if r := post(t, h, "/settings", url.Values{"date_order": {"mdy"}, "clock": {"13"}}); message(r) != "Choose 12-hour or 24-hour." ||
		!strings.HasSuffix(r.location, "#times") {
		t.Errorf("unknown clock: %q -> %s", message(r), r.location)
	}

	// Newly saved stories go at the top until bottom is chosen.
	if page := get(t, h, "/settings").body; !strings.Contains(page, `name="new_saved" value="top" checked`) {
		t.Error("settings should show newly saved stories going at the top")
	}
	if r := post(t, h, "/settings", url.Values{"new_saved": {"bottom"}}); message(r) != "Settings applied." {
		t.Errorf("new saved: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.NewSaved != "bottom" {
		t.Errorf("new saved = %q", set.NewSaved)
	}
	if r := post(t, h, "/settings", url.Values{"new_saved": {"middle"}}); message(r) != `Choose "Top" or "Bottom".` {
		t.Errorf("unknown new saved: %q", message(r))
	}
	// Choosing a folder when saving is off until turned on.
	if page := get(t, h, "/settings").body; !strings.Contains(page, `name="pick_folder" value="off" checked`) {
		t.Error("settings should show choosing a folder when saving off")
	}
	if r := post(t, h, "/settings", url.Values{"pick_folder": {"on"}}); message(r) != "Settings applied." {
		t.Errorf("pick folder: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.PickFolder != "on" {
		t.Errorf("pick folder = %q", set.PickFolder)
	}
	if r := post(t, h, "/settings", url.Values{"pick_folder": {"maybe"}}); message(r) != `Choose "On" or "Off" for choosing a folder when saving.` {
		t.Errorf("unknown pick folder: %q", message(r))
	}

	// Import a Base16 scheme: it's added and chosen.
	if r := postUpload(t, h, "/settings/themes", nil, "scheme", "x.yaml", "base00: 123"); !strings.HasPrefix(message(r), "That isn't a theme Paperwait can use: the scheme has no name") {
		t.Errorf("bad scheme: %q", message(r))
	}
	if r := postUpload(t, h, "/settings/themes", nil, "scheme", "night-owl.yaml", testScheme); message(r) != "Imported Night Owl and switched to it." {
		t.Fatalf("import: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.Theme != "night-owl" {
		t.Errorf("chosen theme %q", set.Theme)
	}
	if page := get(t, h, "/editions").body; !strings.Contains(page, "--paper: #011627;") || !strings.Contains(page, "--primary: #82aaff;") {
		t.Error("pages should use the imported theme")
	}
	settings = get(t, h, "/settings").body
	if !strings.Contains(settings, `value="night-owl" checked`) || !strings.Contains(settings, `form="delete-theme-night-owl"`) ||
		strings.Contains(settings, `By Owl`) || strings.Contains(settings, `form="delete-theme-dracula"`) {
		t.Error("settings page should list the imported theme, deletable, and built-ins not")
	}
	// A scheme named like a built-in doesn't replace it.
	postUpload(t, h, "/settings/themes", nil, "scheme", "x.yaml", strings.Replace(testScheme, "Night Owl", "Dracula", 1))
	if set, _ := st.GetSettings(ctx); set.Theme != "dracula-imported" {
		t.Errorf("clashing name got slug %q", set.Theme)
	}

	// Deleting the chosen theme goes back to Automatic.
	if r := post(t, h, "/settings/themes/dracula-imported/delete", nil); message(r) != "Theme deleted." {
		t.Errorf("delete: %q", message(r))
	}
	if settings := get(t, h, "/settings").body; !strings.Contains(settings, `value="auto" checked`) {
		t.Error("deleting the chosen theme should go back to Automatic")
	}
	if r := post(t, h, "/settings/themes/dracula-imported/delete", nil); message(r) != "That theme was already deleted." {
		t.Errorf("delete twice: %q", message(r))
	}

	// CSS themes: Plain until another is chosen; Rounded is built in.
	if settings := get(t, h, "/settings").body; !strings.Contains(settings, `name="design" value="plain" checked`) ||
		!strings.Contains(settings, `<template data-design="soft">/* ==UserStyle==`) || strings.Contains(settings, `form="delete-design-soft"`) {
		t.Error("settings should show Plain chosen, and Rounded to preview, not deletable")
	}
	if page := get(t, h, "/editions").body; !strings.Contains(page, `<style id="design-css"></style>`) {
		t.Error("Plain should add no stylesheet")
	}
	if r := post(t, h, "/settings", url.Values{"design": {"soft"}}); message(r) != "Settings applied." {
		t.Errorf("choose Rounded: %q", message(r))
	}
	if page := get(t, h, "/editions").body; !strings.Contains(page, `<style id="design-css">/* ==UserStyle==`) {
		t.Error("pages should use Rounded")
	}
	if r := post(t, h, "/settings", url.Values{"design": {"missing"}}); message(r) != "That CSS theme no longer exists." {
		t.Errorf("unknown design: %q", message(r))
	}
	// Importing one adds it and chooses it. It can set colors.
	camo := "/* ==UserStyle==\n@name Camo\n@author Spec\n==/UserStyle== */\n:root { --radius: 9px; --paper: red }"
	if r := postUpload(t, h, "/settings/designs", nil, "design", "camo.css", camo); message(r) != "Imported Camo and switched to it." {
		t.Fatalf("import design: %q", message(r))
	}
	page = get(t, h, "/editions").body
	if i := strings.Index(page, ":root { --radius: 9px; --paper: red }</style>"); i < strings.Index(page, "--font-ui: Helvetica") {
		t.Error("the CSS theme should come after the main stylesheet")
	}
	// It isn't on pages that show secrets.
	for _, path := range []string{"/account", "/account/two-factor"} {
		if page := get(t, h, path).body; strings.Contains(page, "--radius: 9px") || !strings.Contains(page, "--font-ui: Helvetica") {
			t.Errorf("%s should leave off the CSS theme", path)
		}
	}
	settings = get(t, h, "/settings").body
	if !strings.Contains(settings, `name="design" value="camo" checked`) || !strings.Contains(settings, `form="delete-design-camo"`) ||
		strings.Contains(settings, "By Spec") {
		t.Error("settings page should list the imported design, chosen and deletable")
	}
	// Deleting the chosen design goes back to Plain.
	if r := post(t, h, "/settings/designs/camo/delete", nil); message(r) != "CSS theme deleted." {
		t.Errorf("delete design: %q", message(r))
	}
	if settings := get(t, h, "/settings").body; !strings.Contains(settings, `name="design" value="plain" checked`) {
		t.Error("deleting the chosen design should go back to Plain")
	}
	if r := post(t, h, "/settings/designs/camo/delete", nil); message(r) != "That CSS theme was already deleted." {
		t.Errorf("delete design twice: %q", message(r))
	}

	// CSS can't end its style element, and its </ is kept inside it.
	if r := postUpload(t, h, "/settings/designs", nil, "design", "bad.css", "</STYLE><script>"); message(r) !=
		"That isn't a CSS theme Paperwait can use: the CSS can't contain </style>." {
		t.Errorf("style break-out: %q", message(r))
	}
	postUpload(t, h, "/settings/designs", nil, "design", "mine.css", `a::after { content: "</b>" }`)
	if page := get(t, h, "/editions").body; !strings.Contains(page, `<style id="design-css">a::after { content: "<\/b>" }</style>`) {
		t.Error("</ should be kept inside the style element")
	}
	post(t, h, "/settings/designs/mine/delete", nil)
	// Changing appearance leaves other settings alone.
	if set, _ := st.GetSettings(ctx); set.Handles != "show" {
		t.Errorf("settings: %+v", set)
	}
	post(t, h, "/settings", url.Values{"handles": {"hide"}})
	if set, _ := st.GetSettings(ctx); set.Theme != "auto" || set.Handles != "hide" {
		t.Errorf("saving another setting changed the theme: %+v", set)
	}
}

func TestFilters(t *testing.T) {
	ctx := context.Background()
	s, st, db := newServerAt(t, filepath.Join(t.TempDir(), "test.db"))
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "NFL", "0 6 * * *")
	db.Exec(`UPDATE feeds SET created_at = 0 WHERE id = ?`, f.ID)
	f, _ = st.GetFeedByID(ctx, f.ID)
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://nfl", Title: "NFL channel"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://other"})
	srcs, _ := st.ListSources(ctx, f.ID)
	path := "/feeds/" + itoa(f.ID)
	nflPath := path + "/sources/" + itoa(srcs[0].ID)
	otherPath := path + "/sources/" + itoa(srcs[1].ID)
	filters, _ := st.ListFilters(ctx)
	shortsID := filters[0].ID
	shorts := itoa(shortsID)
	contains := func(what, body string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s should contain %q", what, want)
			}
		}
	}

	// The Filters page lists every filter, starting with Hide YouTube Shorts.
	contains("Filters page", get(t, h, "/settings/filters").body, `<a href="/settings/filters" class="current">Filters</a>`, "Hide YouTube Shorts",
		`<section id="nowhere" data-toc>`, `<h2>Not on anywhere</h2>`,
		`<a class="rowlink grow" href="/settings/filters/`+shorts+`">`, `href="/settings/filters/new">+ Add filter</a>`)
	// Settings leaves filters to the Filters page.
	if page := get(t, h, "/settings").body; strings.Contains(page, `id="filters"`) {
		t.Error("the settings page shouldn't have a Filters section")
	}

	// Switch it on for everything.
	contains("filter page", get(t, h, "/settings/filters/"+shorts).body, `<h1>Hide YouTube Shorts</h1>`, `<a href="/settings/filters" rel="up">Filters</a>`,
		`value="hide" checked`, `<option value="link" selected>`, `name="pattern" value="youtube.com/shorts/"`,
		"On by default, everywhere", "not on anywhere yet")
	shortsForm := url.Values{"name": {"Hide YouTube Shorts"}, "action": {"hide"}, "field": {"link"}, "match": {"contains"},
		"pattern": {"youtube.com/shorts/"}, "enabled": {"on"}}
	if r := post(t, h, "/settings/filters/"+shorts, shortsForm); message(r) != "Saved the Hide YouTube Shorts filter." || r.location != "/settings/filters/"+shorts+"?msg=Saved+the+Hide+YouTube+Shorts+filter." {
		t.Errorf("save: %q %s", message(r), r.location)
	}

	// Problems come back on the form.
	for _, tt := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"name": {"x"}, "action": {"hide"}, "field": {"link"}, "match": {"contains"}, "pattern": {" "}}, "A filter needs some text to look for."},
		{url.Values{"name": {"hide youtube shorts"}, "action": {"hide"}, "field": {"link"}, "match": {"contains"}, "pattern": {"x"}}, `There's already a filter called "hide youtube shorts". Filter names are shared`},
		{url.Values{"name": {"x"}, "action": {"hide"}, "field": {"summary"}, "match": {"regex"}, "pattern": {"(sponsor"}}, `"(sponsor" isn't a regular expression Paperwait understands (missing closing )`},
	} {
		if r := post(t, h, "/settings/filters", tt.form); r.code != http.StatusUnprocessableEntity || !strings.HasPrefix(formError(r), tt.want) {
			t.Errorf("%v: %d %q, want %q", tt.form, r.code, formError(r), tt.want)
		}
	}

	// Name from rule fills the name in from the rule, without saving.
	watchForm := url.Values{"name": {"Old name"}, "action": {"hide"}, "field": {"link"}, "match": {"contains"}, "pattern": {"youtube.com/watch"}}
	watchForm.Set("fill", "name")
	if r := post(t, h, "/settings/filters", watchForm); r.code != http.StatusOK ||
		!strings.Contains(r.body, `value="Hide links containing &#34;youtube.com/watch&#34;"`) {
		t.Errorf("name from rule: %d %q", r.code, formError(r))
	}
	if fs, _ := st.ListFilters(ctx); len(fs) != len(filters) {
		t.Errorf("name from rule saved a filter: %d filters, want %d", len(fs), len(filters))
	}
	// Saved without a name, a filter is named from its rule.
	watchForm.Del("fill")
	watchForm.Set("name", "")
	if r := post(t, h, "/settings/filters", watchForm); message(r) != `Added the Hide links containing "youtube.com/watch" filter.` {
		t.Errorf("blank name: %q %q", message(r), formError(r))
	}
	for _, fl := range func() []store.Filter { fs, _ := st.ListFilters(ctx); return fs }() {
		if fl.Pattern == "youtube.com/watch" {
			st.DeleteFilter(ctx, fl.ID)
		}
	}

	// A feed's page lets it choose about the filters on there by default,
	// and links to its own list of filters, for the rest.
	contains("feed settings", get(t, h, path+"/settings").body, `name="filter_`+shorts+`" value="inherit" checked`,
		"Default (on)", "On by default, from &#34;Filters&#34;", `href="`+path+`/filters">Manage filters</a>`)
	// Its list says where defaults come from in its headings, not on each filter.
	if strings.Contains(get(t, h, path+"/filters").body, "On by default, from &#34;Filters&#34;") {
		t.Error("the feed's list shouldn't repeat where each default comes from")
	}
	contains("feed's filters", get(t, h, path+"/filters").body, `<h1>Filters</h1>`, `<a href="`+path+`" rel="up">NFL</a>`, `<title>Filters for NFL · Paperwait</title>`,
		`action="`+path+`/filters/choices"`, `<section id="default" data-toc>`, `<h2>On by default</h2>`, `name="filter_`+shorts+`" value="inherit" checked`, "Default (on)",
		`href="`+path+`/filters/new">+ Add filter</a>`)
	if r := post(t, h, path+"/filters/choices", url.Values{"filter_" + shorts: {"off"}}); r.location != path+"/filters?msg=Saved+the+filters+for+NFL." {
		t.Errorf("saving the feed's choices: %s", r.location)
	}
	if c, _ := st.FeedChoices(ctx, f.ID); len(c) != 1 || c[shortsID] {
		t.Errorf("feed choices: %v", c)
	}
	contains("feed settings", get(t, h, path+"/settings").body, `name="filter_`+shorts+`" value="off" checked`)
	contains("feed's filters", get(t, h, path+"/filters").body, `<section id="here" data-toc>`, `<h2>Set for this feed</h2>`)
	// Saving the feed's form keeps choices it didn't post.
	postFile(t, h, path, url.Values{"name": {"NFL"}, "frequency": {"daily"}}, "")
	if c, _ := st.FeedChoices(ctx, f.ID); len(c) != 1 || c[shortsID] {
		t.Errorf("feed choices after saving the feed: %v", c)
	}

	// The NFL channel turns Shorts back on, and adds a filter for one series.
	contains("source page", get(t, h, nflPath).body, "No filters apply here.", `href="`+nflPath+`/filters">Manage filters</a>`)
	contains("source's filters", get(t, h, nflPath+"/filters").body, `<section id="feed" data-toc>`, `<h2>Set for NFL</h2>`, "Default (off)")
	post(t, h, nflPath+"/filters/choices", url.Values{"filter_" + shorts: {"on"}})
	// The page for a new filter is the same from every list, except that
	// from a feed's or source's it can be turned on there too.
	newPage := get(t, h, nflPath+"/filters/new").body
	contains("source's new filter page", newPage, `<a href="/settings/filters" rel="up">Filters</a>`,
		`name="enabled" value="on" > On by default, everywhere`, `name="here" value="on" checked> Also turn on for NFL channel`,
		`name="action" value="prefer" ><span>Prefer</span>`)
	if global := get(t, h, "/settings/filters/new").body; strings.Contains(global, `name="here"`) || !strings.Contains(global, `name="enabled" value="on" > On by default`) {
		t.Error("a new filter from the Filters page starts off, with nowhere else to turn it on")
	}
	r := post(t, h, nflPath+"/filters", url.Values{"name": {"Top 100 only"}, "action": {"only"}, "field": {"title"},
		"match": {"contains"}, "pattern": {"NFL Top 100"}, "here": {"on"}})
	if message(r) != "Added the Top 100 only filter." || !strings.HasPrefix(r.location, nflPath+"/filters/") {
		t.Errorf("add source filter: %q %s", message(r), r.location)
	}
	filters, _ = st.ListFilters(ctx)
	var top100 store.Filter
	for _, fl := range filters {
		if fl.Name == "Top 100 only" {
			top100 = fl
		}
	}
	top := itoa(top100.ID)
	// It's off by default, and on just for the NFL channel.
	if top100.Enabled || top100.Action != store.Only || top100.Pattern != "NFL Top 100" {
		t.Fatalf("source filter: %+v", top100)
	}
	if c, _ := st.SourceChoices(ctx, f.ID); !c[srcs[0].ID][top100.ID] || !c[srcs[0].ID][shortsID] || len(c[srcs[1].ID]) != 0 {
		t.Errorf("source choices: %v", c)
	}
	contains("source page", get(t, h, nflPath).body, `name="filter_`+shorts+`" value="on" checked`,
		`name="filter_`+top+`" value="on" checked`, `href="`+nflPath+`/filters/`+top+`">Edit</a>`)
	// Other sources can use it too, from their own list.
	other := get(t, h, otherPath).body
	contains("another source's page", other, "No filters apply here.")
	if strings.Contains(other, "Top 100") {
		t.Error("another source's page only shows filters that apply to it")
	}
	contains("another source's filters", get(t, h, otherPath+"/filters").body, `name="filter_`+top+`" value="inherit" checked`)
	// Its list puts the filters set for it first, then the feed's, then
	// those on by default, then the rest.
	inOrder := func(what, body string, wants ...string) {
		t.Helper()
		at := 0
		for _, want := range wants {
			i := strings.Index(body[at:], want)
			if i < 0 {
				t.Errorf("%s should contain %q after %q", what, want, body[:at][max(0, at-40):])
				return
			}
			at += i + len(want)
		}
	}
	nflList := get(t, h, nflPath+"/filters").body
	inOrder("source's filters", nflList, `<section id="here" data-toc>`, `<h2>Set for this source</h2>`, "Hide YouTube Shorts", "Top 100 only")
	if strings.Contains(nflList, `<h2 id="feed"`) {
		t.Error("the NFL channel's own choices should take its filters out of NFL's group")
	}
	inOrder("another source's filters", get(t, h, otherPath+"/filters").body, `<section id="feed" data-toc>`, `<h2>Set for NFL</h2>`,
		"Hide YouTube Shorts", `<section id="other" data-toc>`, `<h2>Other</h2>`, "Top 100 only")
	// The NFL channel's page lists them without its list's headings.
	if strings.Contains(get(t, h, nflPath).body, `<h2>Set for this source</h2>`) {
		t.Error("a source's page shouldn't group its filters")
	}
	// The Filters page groups them: on by default (Shorts, even though
	// NFL turns it off), on for some feeds, on for some sources, then the
	// rest. One on for a feed and a source counts as on for some feeds.
	filtersPage := get(t, h, "/settings/filters").body
	inOrder("Filters page", filtersPage, `<section id="default" data-toc>`, `<h2>On by default</h2>`,
		"Hide YouTube Shorts", `<section id="sources" data-toc>`, `<h2>On for some sources</h2>`, `<span class="name">Top 100 only</span>`)
	if strings.Contains(filtersPage, `<h2 id="feeds"`) {
		t.Error("no filter is on for some feeds yet")
	}
	st.SetFeedChoice(ctx, f.ID, top100.ID, true)
	inOrder("Filters page", get(t, h, "/settings/filters").body, `<section id="feeds" data-toc>`, `<h2>On for some feeds</h2>`, `<span class="name">Top 100 only</span>`)
	st.SetFeedChoices(ctx, f.ID, store.Choices{shortsID: false})
	edit := get(t, h, "/settings/filters/"+top).body
	contains("filter page", edit, `Turned on for: <a href="`+nflPath+`#filters">NFL channel (in NFL)</a>`)
	if strings.Contains(edit, "Turned off for") {
		t.Error("Top 100 isn't turned off anywhere")
	}
	contains("Shorts' page", get(t, h, "/settings/filters/"+shorts).body, `Turned on for: <a href="`+nflPath+`#filters">NFL channel (in NFL)</a>`,
		`Turned off for: <a href="`+path+`/settings#filters">NFL</a>`, "except where turned off")
	// Editing it is the same page from every list, with no choices of its own.
	for _, p := range []string{otherPath + "/filters/" + top, path + "/filters/" + top, "/settings/filters/" + top} {
		if r := get(t, h, p); r.code != 200 || strings.Contains(r.body, `name="here"`) || strings.Contains(r.body, `name="choice"`) ||
			!strings.Contains(r.body, "On by default, everywhere") {
			t.Errorf("%s: %d", p, r.code)
		}
	}

	// Only the NFL channel's Top 100 videos, with no Shorts, make the latest
	// edition.
	end := schedule.Prev(f.Schedule, "UTC", time.Now().Add(time.Second))
	now := end.Add(-time.Hour)
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "1", Title: "NFL Top 100: #1", Link: "https://www.youtube.com/watch?v=a", PublishedAt: now},
		{GUID: "2", Title: "NFL Top 100: #2", Link: "https://www.youtube.com/shorts/b", PublishedAt: now},
		{GUID: "3", Title: "Game highlights", Link: "https://www.youtube.com/watch?v=c", PublishedAt: now},
	})
	st.UpsertItems(ctx, srcs[1].ID, []store.NewItem{{GUID: "1", Title: "A short", Link: "https://www.youtube.com/shorts/d", PublishedAt: now}})
	r = get(t, h, get(t, h, path+"/latest").location)
	if !strings.Contains(r.body, "NFL Top 100: #1") || strings.Contains(r.body, "NFL Top 100: #2") ||
		strings.Contains(r.body, "Game highlights") || !strings.Contains(r.body, "A short") {
		t.Errorf("latest edition: %s", r.body)
	}

	// Saving it from another source's list changes the filter, not that
	// source's choices, and stays on its page.
	topForm := url.Values{"name": {"Top 100 only"}, "action": {"only"}, "field": {"title"}, "match": {"contains"},
		"pattern": {"NFL Top 100"}, "here": {"on"}}
	if r := post(t, h, otherPath+"/filters/"+top, topForm); message(r) != "Saved the Top 100 only filter." ||
		r.location != otherPath+"/filters/"+top+"?msg=Saved+the+Top+100+only+filter." {
		t.Errorf("saving from elsewhere: %q %s", message(r), r.location)
	}
	if c, _ := st.SourceChoices(ctx, f.ID); len(c[srcs[1].ID]) != 0 {
		t.Errorf("other source's choices: %v", c)
	}
	if fs, _ := st.ListFilters(ctx); slices.ContainsFunc(fs, func(fl store.Filter) bool { return fl.ID == top100.ID && fl.Enabled }) {
		t.Error("the default stays off unless ticked")
	}
	// Choosing Default on the source's own page drops its choice there.
	post(t, h, nflPath, url.Values{"url": {"http://nfl"}, "title": {"NFL channel"}, "filter_" + top: {"inherit"}, "filter_" + shorts: {"on"}})
	if c, _ := st.SourceChoices(ctx, f.ID); len(c[srcs[0].ID]) != 1 || !c[srcs[0].ID][shortsID] {
		t.Errorf("source choices after Default on its page: %v", c)
	}

	// A regex filter on the summary, from the Filters page.
	r = post(t, h, "/settings/filters", url.Values{"name": {"No sponsors"}, "action": {"hide"}, "field": {"summary"},
		"match": {"regex"}, "pattern": {`\bsponsor(ed)?\b`}, "enabled": {"on"}})
	if message(r) != "Added the No sponsors filter." {
		t.Fatalf("regex filter: %q %q", message(r), formError(r))
	}
	filters, _ = st.ListFilters(ctx)
	var noSponsors store.Filter
	for _, fl := range filters {
		if fl.Name == "No sponsors" {
			noSponsors = fl
		}
	}
	contains("filter page", get(t, h, "/settings/filters/"+itoa(noSponsors.ID)).body, `<option value="summary" selected>`,
		`<option value="regex" selected>matches the pattern</option>`)

	// Deleting a filter takes it off every page.
	if r := post(t, h, nflPath+"/filters/"+top+"/delete", nil); message(r) != "Deleted the Top 100 only filter." {
		t.Errorf("delete: %q", message(r))
	}
	if strings.Contains(get(t, h, nflPath+"/filters").body, "Top 100 only") {
		t.Error("deleted filter still shown")
	}
}

func TestTransferSources(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	from, _ := st.CreateFeed(ctx, "From", "0 6 * * *")
	to, _ := st.CreateFeed(ctx, "To", "")
	news, _ := st.CreateSection(ctx, from.ID, "News")
	st.AddSource(ctx, from.ID, store.SourceFields{URL: "http://a", Title: "A", SectionID: news.ID})
	st.AddSource(ctx, from.ID, store.SourceFields{URL: "http://b", Title: "B"})
	st.AddSource(ctx, to.ID, store.SourceFields{URL: "http://b", Title: "B too"})
	srcs, _ := st.ListSources(ctx, from.ID)
	path := "/feeds/" + itoa(from.ID)

	r := get(t, h, path)
	if !strings.Contains(r.body, `name="source" value="`+itoa(srcs[0].ID)+`" form="transfer"`) ||
		!strings.Contains(r.body, `<option value="`+itoa(to.ID)+`">To</option>`) || strings.Contains(r.body, `">From</option>`) {
		t.Errorf("feed page should offer the other feeds: %s", r.body)
	}
	if r := get(t, h, path+"/settings"); !strings.Contains(r.body, "Copy every source to") {
		t.Error("settings should offer copying every source")
	}

	if r := post(t, h, path+"/sources/transfer", url.Values{"to": {itoa(to.ID)}, "action": {"move"}}); !strings.Contains(r.location, "err=Select+the+sources+to+move+first.") {
		t.Errorf("nothing ticked: %q", r.location)
	}
	r = post(t, h, path+"/sources/transfer", url.Values{"to": {itoa(to.ID)}, "action": {"copy"},
		"source": {itoa(srcs[0].ID), itoa(srcs[1].ID)}})
	if want := "Copied 1 source to To. To already has this one: B."; message(r) != want || !strings.HasPrefix(r.location, path+"?") {
		t.Errorf("copy: %q at %q, want %q", message(r), r.location, want)
	}
	if got, _ := st.ListSources(ctx, to.ID); len(got) != 2 || got[1].SectionName != "News" {
		t.Errorf("after copy: %+v", got)
	}

	// Moving everything to a new feed, set up like this one, goes there.
	r = post(t, h, path+"/sources/transfer", url.Values{"to": {"new"}, "name": {"Copy"}, "action": {"move"},
		"all": {"1"}, "back": {"settings"}})
	dup, err := st.GetFeed(ctx, "Copy")
	if err != nil || dup.Schedule != "0 6 * * *" {
		t.Fatalf("new feed = %+v, err=%v", dup, err)
	}
	if message(r) != "Moved 2 sources to Copy." || !strings.HasPrefix(r.location, "/feeds/"+itoa(dup.ID)+"?") {
		t.Errorf("move to a new feed: %q at %q", message(r), r.location)
	}
	if got, _ := st.ListSources(ctx, from.ID); len(got) != 0 {
		t.Errorf("moved sources still in the feed: %+v", got)
	}
	r = post(t, h, path+"/sources/transfer", url.Values{"to": {"new"}, "name": {"To"}, "all": {"1"}, "back": {"settings"}})
	if !strings.HasPrefix(r.location, path+"/settings?err=") || !strings.Contains(r.location, "already+a+feed+called+To") {
		t.Errorf("new feed with a taken name: %q", r.location)
	}
	if r := post(t, h, path+"/sources/transfer", url.Values{"to": {"999"}, "all": {"1"}}); !strings.Contains(r.location, "err=That+feed+is+gone") {
		t.Errorf("missing feed: %q", r.location)
	}
	// The ticked sources can be deleted instead, whatever feed is chosen.
	toSrcs, _ := st.ListSources(ctx, to.ID)
	if r := post(t, h, "/feeds/"+itoa(to.ID)+"/sources/transfer", url.Values{"action": {"delete"}}); !strings.Contains(r.location, "err=Select+the+sources+to+delete+first.") {
		t.Errorf("nothing ticked to delete: %q", r.location)
	}
	r = post(t, h, "/feeds/"+itoa(to.ID)+"/sources/transfer", url.Values{"to": {"new"}, "action": {"delete"},
		"source": {itoa(toSrcs[0].ID), itoa(toSrcs[1].ID)}})
	if message(r) != "Deleted 2 sources." || !strings.HasPrefix(r.location, "/feeds/"+itoa(to.ID)+"?") {
		t.Errorf("delete: %q at %q", message(r), r.location)
	}
	if got, _ := st.ListSources(ctx, to.ID); len(got) != 0 {
		t.Errorf("deleted sources still in the feed: %+v", got)
	}
}

func TestFindFeed(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	rss := rssServer(t)
	page := func(feeds ...string) string {
		var links string
		for _, f := range feeds {
			links += `<link rel="alternate" type="application/rss+xml" href="` + rss.URL + f + `">`
		}
		return "<html><head>" + links + "</head></html>"
	}
	pages := map[string]string{"/one": page("/a.xml"), "/two": page("/b.xml", "/c.xml"), "/none": page()}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := pages[r.URL.Path]; ok {
			fmt.Fprint(w, p)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(site.Close)
	f, _ := st.CreateFeed(ctx, "F", "")
	path := "/feeds/" + itoa(f.ID)
	box := func(r response) string {
		_, after, _ := strings.Cut(r.body, `id="url" name="url" value="`)
		v, _, _ := strings.Cut(after, `"`)
		return v
	}

	// Find feed puts the feed a page leads to in the box, keeping the rest of the form.
	r := post(t, h, path+"/sources/find", url.Values{"url": {site.URL + "/one"}, "title": {"Mine"}})
	if box(r) != rss.URL+"/a.xml" || !strings.Contains(r.body, "Found a blog.") || !strings.Contains(r.body, `name="title" value="Mine"`) {
		t.Errorf("one feed: box %q", box(r))
	}
	// The name's hint becomes the found feed's title, the name it takes if left empty.
	if !strings.Contains(r.body, `placeholder="a blog" data-find-hint`) {
		t.Errorf("one feed: the name's hint should be the feed's title: %s", r.body)
	}
	if r := post(t, h, path+"/sources/find", url.Values{"url": {rss.URL + "/a.xml"}}); !strings.Contains(r.body, "already a feed") {
		t.Error("finding a feed should say it already is one")
	}
	// Several are offered, each with a Use button that puts it in the box.
	r = post(t, h, path+"/sources/find", url.Values{"url": {site.URL + "/two"}})
	for _, want := range []string{"offers 2 feeds", "c blog", `name="use" value="` + rss.URL + `/c.xml"`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("pick list should contain %q", want)
		}
	}
	if box(r) != site.URL+"/two" {
		t.Errorf("the box keeps the page until one is used: %q", box(r))
	}
	if !strings.Contains(r.body, `name="found-title" value="c blog"`) {
		t.Error("pick list should post each feed's title beside its Use")
	}
	use := url.Values{"url": {site.URL + "/two"}, "use": {rss.URL + "/c.xml"},
		"found-url": {rss.URL + "/b.xml", rss.URL + "/c.xml"}, "found-title": {"b blog", "c blog"}}
	if r := post(t, h, path+"/sources/find", use); box(r) != rss.URL+"/c.xml" || !strings.Contains(r.body, `placeholder="c blog"`) {
		t.Errorf("use: box %q, and the name's hint should be the feed's title", box(r))
	}
	if r := post(t, h, path+"/sources/find", url.Values{"url": {site.URL + "/none"}}); !strings.Contains(formError(r), "Couldn't find a feed") {
		t.Errorf("no feed: %q", formError(r))
	}
	// An existing source's page finds feeds too.
	post(t, h, path+"/sources", url.Values{"url": {site.URL + "/none"}})
	srcs, _ := st.ListSources(ctx, f.ID)
	if r := post(t, h, path+"/sources/"+itoa(srcs[0].ID)+"/find", url.Values{"url": {site.URL + "/one"}}); box(r) != rss.URL+"/a.xml" ||
		!strings.Contains(r.body, "Save changes") {
		t.Errorf("edit page find: box %q", box(r))
	}
	// Finding saves nothing; Add source adds what's in the box as it is.
	if len(srcs) != 1 || srcs[0].URL != site.URL+"/none" {
		t.Errorf("sources: %+v", srcs)
	}

	// The Feeds page links to the failing sources page, which lists them
	// under their feed, to edit or delete from there.
	none := srcs[0]
	feeds := get(t, h, "/feeds").body
	for _, want := range []string{`href="/feeds/failing"`, "1 source is failing", `href="/feeds/failing#feed-` + itoa(f.ID) + `"`} {
		if !strings.Contains(feeds, want) {
			t.Errorf("feeds page should contain %q", want)
		}
	}
	failing := get(t, h, "/feeds/failing").body
	for _, want := range []string{`id="feed-` + itoa(f.ID) + `"`, site.URL + "/none", path + "/sources/" + itoa(none.ID) + `"`,
		`action="` + path + "/sources/" + itoa(none.ID) + `/delete?back=failing"`} {
		if !strings.Contains(failing, want) {
			t.Errorf("failing page should contain %q", want)
		}
	}
	post(t, h, path+"/sources", url.Values{"url": {rss.URL + "/a.xml"}})
	if strings.Contains(get(t, h, "/feeds/failing").body, rss.URL+"/a.xml") {
		t.Error("a working source isn't failing")
	}
	r = post(t, h, path+"/sources/"+itoa(none.ID)+"/delete?back=failing", nil)
	if !strings.HasPrefix(r.location, "/feeds/failing?") {
		t.Errorf("delete from the failing page should go back there, went to %q", r.location)
	}
	if strings.Contains(get(t, h, "/feeds").body, "failing") {
		t.Error("nothing is failing now")
	}
	if !strings.Contains(get(t, h, "/feeds/failing").body, "No sources are failing") {
		t.Error("the failing page should say nothing is failing")
	}
}

func TestParents(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "Morning", "")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, f.ID)
	feedPath := "/feeds/" + itoa(f.ID)
	sourcePath := feedPath + "/sources/" + itoa(srcs[0].ID)

	// A page's parent is what lists what it shows, however it was reached:
	// a filter's is Filters, even from a source's list of them.
	for _, tt := range []struct{ page, want, url string }{
		{"/feeds", "", ""},
		{"/settings/filters", "", ""},
		{"/feeds/failing", "", ""},
		{"/add", "", ""},
		{"/feeds/new", "Feeds", "/feeds"},
		{feedPath, "Feeds", "/feeds"},
		{feedPath + "/settings", "Morning", feedPath},
		{feedPath + "/sources/new", "Morning", feedPath},
		{sourcePath, "Morning", feedPath},
		{feedPath + "/filters", "Morning", feedPath},
		{sourcePath + "/filters", "Wire", sourcePath},
		{sourcePath + "/filters/new", "Filters", "/settings/filters"},
		{"/settings/filters/new", "Filters", "/settings/filters"},
	} {
		r := get(t, h, tt.page)
		if got := parent(r); got != tt.want || (tt.url != "" && !strings.Contains(r.body, `<a href="`+tt.url+`" rel="up">`)) {
			t.Errorf("%s: parent %q, want %q at %s", tt.page, got, tt.want, tt.url)
		}
	}
	// Filters is in the menu, current on its page.
	if r := get(t, h, "/settings/filters"); !strings.Contains(r.body, `<a href="/settings/filters" class="current">Filters</a>`) {
		t.Errorf("Filters should be current in the menu: %s", r.body)
	}
}

// emailed is a stand-in for the email mode, keeping what it sends.
type emailed struct{ editions []reader.Rendered }

func (e *emailed) Send(_ context.Context, _ *store.Store, ed reader.Rendered) error {
	e.editions = append(e.editions, ed)
	return nil
}

func TestEmailLatest(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *") // delivered on the web only
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, f.ID)
	last := schedule.Prev(f.Schedule, "UTC", time.Now().Add(time.Second))
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "1", Title: "news", PublishedAt: last.Add(-time.Hour)}})
	send := "/feeds/" + itoa(f.ID) + "/latest/send"

	// Without email set up on the server, there's no offer to email it.
	if r := get(t, s.Handler(), "/editions"); strings.Contains(r.body, "Email latest edition") {
		t.Error("offered to email without email set up")
	}
	if r := post(t, s.Handler(), send, nil); message(r) != "Sending email isn't set up on the server." {
		t.Errorf("send without email: %q", message(r))
	}

	// With it set up, any feed's latest edition can be emailed.
	mode := &emailed{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s.handler = Handler(st, s.Builder, &deliver.Deliverer{Store: st, Modes: map[string]deliver.Mode{deliver.Email: mode}, Log: log}, nil, log)
	h := s.Handler()
	if r := get(t, h, "/editions"); !strings.Contains(r.body, `action="`+send+`">
  <button class="pin" aria-label="Email latest edition"`) {
		t.Errorf("a web-only feed should offer to email its latest edition: %s", r.body)
	}
	if r := post(t, h, send, nil); message(r) != "Sent Morning's latest edition." || len(mode.editions) != 1 {
		t.Errorf("send: %q, sent %d", message(r), len(mode.editions))
	}
	if r := post(t, h, send, nil); message(r) != "Morning's latest edition was just sent. You can send it again in 5 minutes." ||
		len(mode.editions) != 1 {
		t.Errorf("sending it again: %q, sent %d", message(r), len(mode.editions))
	}
	// The Feeds page doesn't offer it: that's the Editions page's job.
	if r := get(t, h, "/feeds"); strings.Contains(r.body, "Email latest edition") {
		t.Error("the Feeds page offers to email the latest edition")
	}
}

// Item actions sit in ⋯ menus until pinned in Settings, which shows each on
// its items instead, on every page; a menu with nothing left is empty, and
// the choice is backed up with the other settings.
func TestPinnedActions(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "Alpha", "0 6 * * *")
	saved, _ := st.SaveLink(ctx, store.SavedLink{Link: "https://example.com/a", Title: "Kept", Site: "Ex"})
	deleteFeed := `action="/feeds/` + itoa(f.ID) + `/delete"`
	remove := `action="/saved/` + itoa(saved) + `/remove"`
	// pinned says whether the page has the action on its item: before the
	// item's ⋯ menu, rather than in it.
	pinned := func(page, action, menu string) bool {
		i, j := strings.Index(page, action), strings.Index(page, menu)
		if i < 0 || j < 0 || strings.Count(page, action) != 1 {
			t.Fatalf("%s should be on the page once, with the menu %s: %s", action, menu, page)
		}
		return i < j
	}
	feedMenu, savedMenu := `<summary aria-label="More for Alpha">`, `<summary aria-label="More for Kept">`

	if set, _ := st.GetSettings(ctx); !slices.Equal(set.Pinned, []string{"save"}) {
		t.Errorf("only Save should be pinned to start with: %q", set.Pinned)
	}
	if pinned(get(t, h, "/feeds").body, deleteFeed, feedMenu) || pinned(get(t, h, "/saved").body, remove, savedMenu) {
		t.Error("unpinned, Delete and Remove should be in their menus")
	}

	// Actions that need more than a press are a line in the menu, or pinned,
	// an icon, that opens what they need in a dialog named for the item.
	post(t, h, "/saved/folders", url.Values{"name": {"Reading"}})
	news, _ := st.CreateSection(ctx, f.ID, "News")
	st.CreateSection(ctx, f.ID, "Tech")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/a", Title: "Wire", SectionID: news.ID})
	feedPage := "/feeds/" + itoa(f.ID)
	sourceMenu := `<summary aria-label="More for Wire">`
	for _, tt := range []struct{ page, sub string }{
		{"/saved", `<details class="sub" data-dialog="Kept"><summary>Move to folder</summary>`},
		{"/saved", `<details class="sub" data-dialog="Reading"><summary>Rename</summary>`},
		{feedPage, `<details class="sub" data-dialog="Wire"><summary>Section</summary>`},
		{feedPage, `<details class="sub" data-dialog="News"><summary>Rename</summary>`},
	} {
		if page := get(t, h, tt.page).body; !strings.Contains(page, tt.sub) {
			t.Errorf("%s should have %s in a menu: %s", tt.page, tt.sub, page)
		}
	}
	post(t, h, "/settings", url.Values{"pinned": {"folder", "section", "rename"}})
	for _, tt := range []struct{ page, icon, menu string }{
		{"/saved", `<details class="menu" data-dialog="Kept"><summary class="pin" aria-label="Move to folder"`, savedMenu},
		{feedPage, `<details class="menu" data-dialog="Wire"><summary class="pin" aria-label="Section"`, sourceMenu},
		{feedPage, `<details class="menu" data-dialog="News"><summary class="pin" aria-label="Rename"`, `<summary aria-label="More for News">`},
	} {
		page := get(t, h, tt.page).body
		if i, j := strings.Index(page, tt.icon), strings.Index(page, tt.menu); i < 0 || i > j || strings.Contains(page, `<details class="sub"`) {
			t.Errorf("pinned, %s should open from its icon, not the menu: %s", tt.icon, page)
		}
	}
	post(t, h, "/settings", url.Values{"pinned": {""}})

	r := post(t, h, "/settings", url.Values{"pinned": {"remove", "delete", "bogus"}})
	if message(r) != "Settings applied." || r.location != "/settings?msg=Settings+applied." {
		t.Errorf("pin: %q %q", message(r), r.location)
	}
	if set, _ := st.GetSettings(ctx); !slices.Equal(set.Pinned, []string{"delete", "remove"}) {
		t.Errorf("pinned = %q, want only the known ones, in order", set.Pinned)
	}
	if page := get(t, h, "/settings").body; !strings.Contains(page, `name="pinned" value="delete" checked`) ||
		strings.Contains(page, `name="pinned" value="move" checked`) {
		t.Error("settings should tick the pinned actions only")
	}
	feeds := get(t, h, "/feeds").body
	if !pinned(feeds, deleteFeed, feedMenu) || !strings.Contains(feeds, `<button class="pin red" aria-label="Delete" title="Delete"><svg class="icon"`) {
		t.Errorf("pinned, Delete should be an icon on the feed's row: %s", feeds)
	}
	if !pinned(get(t, h, "/saved").body, remove, savedMenu) {
		t.Error("pinned, Remove should be on the saved story")
	}

	// Pinning all of a row's actions leaves its menu empty, which the page hides.
	post(t, h, "/settings", url.Values{"pinned": {"select", "delete", "settings", "pin"}})
	if feeds := get(t, h, "/feeds").body; !strings.Contains(feeds, feedMenu+`<svg class="icon"`) || !strings.Contains(feeds, `</svg></summary>`+"\n        <div class=\"items\"></div>") {
		t.Errorf("a menu with everything pinned should be empty: %s", feeds)
	}

	// Backed up with the other settings, and restored.
	if r := get(t, h, "/account/export?part=settings"); !strings.Contains(r.body, `"pinned": [`) {
		t.Errorf("export should include the pinned actions: %s", r.body)
	}
	if r := postConfig(t, h, `{"version": 1, "settings": {"pinned": ["bogus"]}}`); !strings.Contains(message(r), "Settings: pinned should list only") {
		t.Errorf("unknown pinned action: %q", message(r))
	}
	postConfig(t, h, `{"version": 1, "settings": {"clock": "24"}}`)
	if set, _ := st.GetSettings(ctx); len(set.Pinned) != 4 {
		t.Errorf("a file without pinned actions should leave them: %q", set.Pinned)
	}
	postConfig(t, h, `{"version": 1, "settings": {"pinned": ["move"]}}`)
	if set, _ := st.GetSettings(ctx); !slices.Equal(set.Pinned, []string{"move"}) {
		t.Errorf("imported pinned = %q", set.Pinned)
	}
	// Pinned arrows keep their places on every heading, so they line up: of
	// the four folders now, the first's up and the last's down are greyed out.
	post(t, h, "/saved/folders", url.Values{"name": {"Later"}})
	post(t, h, "/saved/folders", url.Values{"name": {"Someday"}})
	greyed := `<button type="button" class="pin" disabled`
	if page := get(t, h, "/saved").body; strings.Count(page, greyed+` aria-label="Move up" title="Already first">`) != 1 ||
		strings.Count(page, greyed+` aria-label="Move down" title="Already last">`) != 1 ||
		strings.Count(page, `<span class="act-name">Move up</span>`) != 3 {
		t.Errorf("four folders should have two arrows each, one greyed out at either end: %s", page)
	}
	// So is Delete on the default folder, which can't be deleted.
	post(t, h, "/settings", url.Values{"pinned": {"move", "delete"}})
	if page := get(t, h, "/saved").body; !strings.Contains(page, greyed+` aria-label="Delete" title="Unsorted can&#39;t be deleted">`) ||
		strings.Count(page, `<span class="act-name">Delete</span>`) != 3 {
		t.Errorf("the default folder's Delete should be greyed out: %s", page)
	}
	post(t, h, "/settings", url.Values{"pinned": {""}})
	if page := get(t, h, "/saved").body; strings.Contains(page, greyed) {
		t.Error("menus need no greyed-out arrows")
	}

	// Unpinning them all puts everything back in the menus.
	post(t, h, "/settings", url.Values{"pinned": {"delete"}})
	if r := post(t, h, "/settings", url.Values{"pinned": {""}}); message(r) != "Settings applied." {
		t.Errorf("unpin all: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.Pinned != nil {
		t.Errorf("unpinned = %q", set.Pinned)
	}
}

// Every setting but the ones acting straight away is one form, with one
// Cancel and Apply for them all. Applying checks everything first, so one
// wrong value changes nothing, and leaves out what isn't sent.
func TestSettingsForm(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	page := get(t, h, "/settings").body
	start, end := strings.Index(page, `<form method="post" action="/settings" enctype="multipart/form-data" id="prefs">`), strings.Index(page, `<section id="about" data-toc>`)
	if start < 0 || end < start {
		t.Fatalf("settings page should start with one form of settings, before About: %s", page)
	}
	prefs := page[start:end]
	for _, name := range []string{"theme", "design", "home", "help", "date_order", "clock",
		"email_to", "new_saved", "pick_folder", "pinned", "handles", "backdrop"} {
		if !strings.Contains(prefs, `name="`+name+`"`) {
			t.Errorf("the settings form should have %s", name)
		}
	}
	if !strings.Contains(prefs, `<div class="applybar">
      <button type="reset" class="secondary">Cancel</button>
      <button data-busy="Applying…">Apply</button>
    </div>
  </form>`) {
		t.Error("the settings form should end with Cancel and Apply")
	}

	r := post(t, h, "/settings", url.Values{"handles": {"hide"}, "help": {"some"}})
	if message(r) != `Choose "Show" or "Hide".` {
		t.Errorf("bad help: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.Handles != "show" {
		t.Error("a wrong setting should leave the others as they were")
	}

	// Drag handles show until hidden, and pages are told which.
	if r := post(t, h, "/settings", url.Values{"handles": {"some"}}); message(r) != `Choose "Show" or "Hide" for drag handles.` {
		t.Errorf("bad handles: %q", message(r))
	}
	post(t, h, "/settings", url.Values{"handles": {"hide"}})
	if page := get(t, h, "/feeds").body; !strings.Contains(page, `data-handles="hide"`) {
		t.Error("pages should know drag handles are hidden")
	}
	if r := get(t, h, "/account/export?part=settings"); !strings.Contains(r.body, `"handles": "hide"`) {
		t.Errorf("export should include drag handles: %s", r.body)
	}
}

// Select is an item action: pinned, every item's checkbox shows; in ⋯
// menus, Select ticks one and the page shows the checkboxes. Bars acting on
// ticked items are marked, for the page to show only while one is ticked.
func TestSelect(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "Alpha", "0 6 * * *")
	st.CreateFeed(ctx, "Beta", "0 6 * * *")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/a", Title: "Wire"})
	st.SaveLink(ctx, store.SavedLink{Link: "https://example.com/a", Title: "Kept", Site: "Ex"})
	selectEntry := `<button type="button" class="act-select" hidden>Select</button>`
	for _, tt := range []struct{ page, menu, bar string }{
		{"/feeds", `<summary aria-label="More for Alpha">`, `id="ticked" class="transfer" data-ticked>`},
		{"/feeds/" + itoa(f.ID), `<summary aria-label="More for Wire">`, `id="transfer" class="transfer" data-ticked>`},
		{"/saved", `<summary aria-label="More for Kept">`, `id="ticked" class="transfer" data-ticked>`},
	} {
		page := get(t, h, tt.page).body
		if i := strings.Index(page, tt.menu); i < 0 || !strings.Contains(page[i:], selectEntry) {
			t.Errorf("%s: Select should be in the item's menu", tt.page)
		}
		if !strings.Contains(page, tt.bar) {
			t.Errorf("%s: the bar for ticked items should be marked", tt.page)
		}
	}
	if page := get(t, h, "/feeds/"+itoa(f.ID)+"/settings").body; strings.Contains(page, `class="transfer" data-ticked`) || !strings.Contains(page, `id="transfer-all" class="transfer">`) {
		t.Error("copying every source doesn't act on ticked ones")
	}
	post(t, h, "/settings", url.Values{"pinned": {"select"}})
	if page := get(t, h, "/feeds").body; strings.Contains(page, `class="act-select"`) || !strings.Contains(page, `name="feed" value="`+itoa(f.ID)+`"`) {
		t.Error("pinned, Select should leave the menus, with the checkboxes still there")
	}
}

// The Editions page lists each feed once, under the time of its latest
// edition with stories in it, the newest first; feeds with none in the past
// year come last, leading to their editions. The sidebar, a feed's latest
// and the email action follow it.
func TestEditionsByRelease(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	feed := func(name, sched string, published ...time.Time) store.Feed {
		f, _ := st.CreateFeed(ctx, name, sched)
		st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/" + name, Title: name})
		srcs, _ := st.ListSources(ctx, f.ID)
		for i, at := range published {
			st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: itoa(int64(i)), Title: name + " story",
				Link: "https://example.com/" + name + itoa(int64(i)), PublishedAt: at}})
		}
		return f
	}
	path := func(f store.Feed, end time.Time) string {
		return "/feeds/" + itoa(f.ID) + "/editions/" + end.UTC().Format("2006-01-02T15:04Z")
	}
	now := time.Now()
	midnight := schedule.Prev("0 0 * * *", "UTC", now.Add(time.Second))
	noon := schedule.Prev("0 12 * * *", "UTC", now.Add(time.Second))
	// Alpha and Bravo came out together; Charlie's latest is empty, so it's
	// under the one two days before; Delta has no stories and Echo none in
	// the past year.
	a := feed("Alpha", "0 0 * * *", midnight.Add(-time.Minute))
	b := feed("Bravo", "0 0 * * *", midnight.Add(-time.Hour))
	charlieEnd := noon.Add(-48 * time.Hour)
	c := feed("Charlie", "0 12 * * *", charlieEnd.Add(-time.Minute))
	d := feed("Delta", "0 6 * * *")
	e := feed("Echo", "0 6 * * *", now.AddDate(0, 0, -400))

	dates := reader.DatesOf(store.DefaultSettings)
	heading := func(n int, at time.Time) string {
		return `<section id="at-` + strconv.Itoa(n) + `" data-toc>
  <h2>` + dates.Date(at) + ", " + dates.Time(at) + "</h2>"
	}
	row := func(f store.Feed, url string) string {
		return `<a class="rowlink row grow" href="` + url + `"><span class="title">` + f.Name + `</span></a>`
	}
	quiet := func(f store.Feed) string {
		return `<li><a class="rowlink row" href="/feeds/` + itoa(f.ID) + `/editions"><span class="title">` + f.Name + `</span></a></li>`
	}
	page := get(t, h, "/editions").body
	order := []string{heading(0, midnight), row(a, path(a, midnight)), row(b, path(b, midnight)),
		heading(1, charlieEnd), row(c, path(c, charlieEnd)), `<section id="quiet" data-toc>
  <h2>Nothing in the past year</h2>`, quiet(d), quiet(e)}
	last := -1
	for _, want := range order {
		i := strings.Index(page, want)
		if i < 0 || i < last || strings.Count(page, want) != 1 {
			t.Fatalf("the page should have %s once, after what's before it: %s", want, page)
		}
		last = i
	}
	if strings.Contains(page, "Latest ") || strings.Contains(page, "More for Delta") {
		t.Errorf("rows shouldn't have their own dates, nor quiet feeds actions: %s", page)
	}
	// The sidebar lists them alike.
	side := `<a href="` + path(a, midnight) + `">Alpha</a>
    <a href="` + path(b, midnight) + `">Bravo</a>
    <a href="` + path(c, charlieEnd) + `">Charlie</a>
    <a href="/feeds/` + itoa(d.ID) + `/editions">Delta</a>
    <a href="/feeds/` + itoa(e.ID) + `/editions">Echo</a>`
	if !strings.Contains(page, side) {
		t.Errorf("the sidebar should be in the same order: %s", page)
	}
	// So does a feed's latest.
	if r := get(t, h, "/feeds/"+itoa(c.ID)+"/latest"); r.location != path(c, charlieEnd) {
		t.Errorf("Charlie's latest: %q, want %q", r.location, path(c, charlieEnd))
	}
	// Email sends the edition the row opens; a quiet feed has none to send.
	mode := &emailed{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s.handler = Handler(st, s.Builder, &deliver.Deliverer{Store: st, Modes: map[string]deliver.Mode{deliver.Email: mode}, Log: log}, nil, log)
	h = s.Handler()
	if r := post(t, h, "/feeds/"+itoa(c.ID)+"/latest/send", nil); message(r) != "Sent Charlie's latest edition." ||
		len(mode.editions) != 1 || !strings.Contains(mode.editions[0].Text, "Charlie story") {
		t.Errorf("send Charlie's: %q, sent %+v", message(r), mode.editions)
	}
	if r := post(t, h, "/feeds/"+itoa(d.ID)+"/latest/send", nil); message(r) != "Delta has no edition with stories in the past year." {
		t.Errorf("send Delta's: %q", message(r))
	}
}

// A feed pinned from the Feeds page is linked before Editions, its link
// current on its editions and left out of the sidebar's list under
// Editions; it can be home, and goes in backups.
func TestFeedPins(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	a, aLast := feedWithEditions(t, st, "Alpha", "0 0 * * *")
	b, bLast := feedWithEditions(t, st, "Bravo", "0 0 * * *")
	pinPath := "/feeds/" + itoa(a.ID) + "/pin"
	link := `<a href="/feeds/` + itoa(a.ID) + `/latest" `

	// In the feed's ⋯ menu.
	feeds := get(t, h, "/feeds").body
	if !strings.Contains(feeds, `action="`+pinPath+`">
  <input type="hidden" name="on" value="1">`) || !strings.Contains(feeds, `<span class="act-name">Pin to sidebar</span>`) {
		t.Errorf("Feeds should offer to pin to the sidebar: %s", feeds)
	}
	if page := get(t, h, "/saved").body; strings.Contains(page, link) {
		t.Error("nothing should be pinned yet")
	}

	if r := post(t, h, pinPath, url.Values{"on": {"1"}}); message(r) != "Pinned Alpha to the sidebar." {
		t.Errorf("pin: %q", message(r))
	}
	feeds = get(t, h, "/feeds").body
	if !strings.Contains(feeds, `<input type="hidden" name="on" value="0">
  <button class="pin on" aria-label="Unpin from sidebar"`) {
		t.Errorf("a pinned feed's action should say so: %s", feeds)
	}
	if page := get(t, h, "/saved").body; !strings.Contains(page, link+`>Alpha</a>
    <a href="/editions" >Editions</a>`) {
		t.Errorf("a pinned feed should be linked before Editions: %s", page)
	}

	// On its editions its link is current, with no list of feeds; Bravo's
	// list under Editions leaves it out.
	for _, path := range []string{editionPath(a, aLast), editionPath(a, aLast.Add(-48*time.Hour)), "/feeds/" + itoa(a.ID) + "/editions"} {
		page := get(t, h, path).body
		if !strings.Contains(page, link+`class="current">Alpha</a>
    <a href="/editions" >Editions</a>`) || strings.Contains(page, `<nav class="subpages"`) {
			t.Errorf("%s: the pinned link should be current, with no list of feeds: %s", path, page)
		}
	}
	page := get(t, h, editionPath(b, bLast)).body
	if !strings.Contains(page, `<a href="/editions" class="current">Editions</a>`) ||
		!strings.Contains(page, `<a href="`+editionPath(b, bLast)+`" class="here-page">Bravo</a>`) ||
		strings.Contains(page, `<a href="`+editionPath(a, aLast)+`"`) {
		t.Errorf("an unpinned feed's edition should list only unpinned feeds under Editions: %s", page)
	}

	// Home can be a pinned feed only.
	home := store.HomeFeed(a.ID)
	if page := get(t, h, "/settings").body; !strings.Contains(page, `value="`+home+`" ><span>Alpha</span>`) ||
		strings.Contains(page, `<span>Bravo</span>`) {
		t.Errorf("settings should offer the pinned feed as home: %s", page)
	}
	if r := post(t, h, "/settings", url.Values{"home": {store.HomeFeed(b.ID)}}); message(r) != `Choose "Editions", "Saved", "Feeds", "Filters", "Settings" or a pinned feed.` {
		t.Errorf("an unpinned feed as home: %q", message(r))
	}
	post(t, h, "/settings", url.Values{"home": {home}, "links": {"sidebar"}})
	if r := get(t, h, "/"); r.location != "/feeds/"+itoa(a.ID)+"/latest" {
		t.Errorf("home should open the pinned feed: %q", r.location)
	}
	if feeds := get(t, h, "/feeds").body; !strings.Contains(feeds, `aria-label="Unpin from sidebar"`) {
		t.Errorf("with the links in the sidebar, the action should say so: %s", feeds)
	}

	// Backed up by name, as IDs change.
	export := get(t, h, "/account/export").body
	if !strings.Contains(export, `"home": "feed:Alpha"`) || strings.Count(export, `"pinned": true`) != 1 {
		t.Errorf("export should pin Alpha and make it home: %s", export)
	}
	if settings := get(t, h, "/account/export?part=settings").body; strings.Contains(settings, `"home"`) {
		t.Errorf("a settings-only export should leave out a feed as home: %s", settings)
	}

	// Unpinned, Editions is home again.
	if r := post(t, h, pinPath, url.Values{"on": {"0"}}); message(r) != "Unpinned Alpha from the sidebar." {
		t.Errorf("unpin: %q", message(r))
	}
	if r := get(t, h, "/"); r.location != "/editions" {
		t.Errorf("home after unpinning: %q", r.location)
	}
	if page := get(t, h, "/saved").body; strings.Contains(page, link) {
		t.Error("an unpinned feed shouldn't be linked")
	}

	// Restoring the backup pins it, and makes it home, again.
	if r := postConfig(t, h, export); message(r) == "" || r.code != http.StatusSeeOther || formError(r) != "" {
		t.Errorf("import: %d %q", r.code, r.location)
	}
	if set, _ := st.GetSettings(ctx); set.Home != home {
		t.Errorf("home after import = %q, want %q", set.Home, home)
	}
	if pins, _ := st.PinnedFeeds(ctx); len(pins) != 1 || pins[0].ID != a.ID {
		t.Errorf("pinned after import: %v", pins)
	}
}

// Pages have the browser load images, fonts and stylesheets only from the
// site, whatever a CSS theme says, and one account's theme is on no other
// account's pages.
func TestCSSThemeKeptIn(t *testing.T) {
	s, st := newServer(t)
	h := s.Handler()
	if r := postUpload(t, h, "/settings/designs", nil, "design", "mine.css", "a { color: red }"); message(r) != "Imported mine and switched to it." {
		t.Fatalf("import: %q", message(r))
	}
	req := httptest.NewRequest("GET", "/editions", nil)
	req.AddCookie(&http.Cookie{Name: "paperwait_session", Value: s.session})
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "a { color: red }") {
		t.Error("the page should use the CSS theme")
	}
	policy := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"img-src 'self' data:;", "font-src 'self' data:;", "style-src 'self' 'unsafe-inline'"} {
		if !strings.Contains(policy, want) {
			t.Errorf("policy %q should have %s", policy, want)
		}
	}

	addAccount(t, st, "other@example.com", testPassword)
	session := logIn(t, s.handler, "other@example.com", testPassword)
	for _, path := range []string{"/editions", "/settings"} {
		if r, _ := as(t, s.handler, "GET", path, session, nil); r.code != http.StatusOK || strings.Contains(r.body, "a { color: red }") {
			t.Errorf("another account's %s has the theme", path)
		}
	}
}

// Every theme but Automatic can be exported, from its ⋯ menu or pinned, and
// imported ones deleted there too. An account exports only its own.
func TestThemeMenus(t *testing.T) {
	s, st := newServer(t)
	h := s.Handler()
	css := "/* ==UserStyle==\n@name A/B\n==/UserStyle== */\na::after { content: \"</b>\" }\n"
	postUpload(t, h, "/settings/designs", nil, "design", "ab.css", css)
	if r := get(t, h, "/settings/designs/a-b/export"); r.body != css {
		t.Errorf("exported CSS: %q", r.body)
	}
	scheme := get(t, h, "/settings/themes/dark/export").body
	if !strings.Contains(scheme, "system: base16") || !strings.Contains(scheme, `base00: "#1e1c19"`) {
		t.Errorf("exported scheme: %s", scheme)
	}
	if r := postUpload(t, h, "/settings/themes", nil, "scheme", "dark.yaml", scheme); message(r) != "Imported Dark and switched to it." {
		t.Errorf("import the exported scheme: %q", message(r))
	}
	if again := get(t, h, "/settings/themes/dark-imported/export").body; again != scheme {
		t.Errorf("exported again: %s", again)
	}

	for _, pinned := range []string{"", "export,delete"} {
		post(t, h, "/settings", url.Values{"pinned": strings.Split(pinned, ",")})
		page := get(t, h, "/settings").body
		for _, slug := range []string{"themes/light", "themes/dark-imported", "designs/plain", "designs/soft", "designs/a-b"} {
			if strings.Count(page, `href="/settings/`+slug+`/export"`) != 1 {
				t.Errorf("pinned %q: %s should have one Export", pinned, slug)
			}
		}
		for form, want := range map[string]int{"theme-dark-imported": 1, "design-a-b": 1, "theme-dark": 0, "design-soft": 0, "design-plain": 0} {
			if strings.Count(page, `form="delete-`+form+`"`) != want || strings.Count(page, `id="delete-`+form+`"`) != want {
				t.Errorf("pinned %q: %s should have %d Delete", pinned, form, want)
			}
		}
		if strings.Contains(page, "/settings/themes/auto/export") {
			t.Error("Automatic has no file to export")
		}
	}

	addAccount(t, st, "other@example.com", testPassword)
	session := logIn(t, s.handler, "other@example.com", testPassword)
	for _, path := range []string{"/settings/designs/a-b/export", "/settings/themes/dark-imported/export"} {
		if r, _ := as(t, s.handler, "GET", path, session, nil); r.code != http.StatusSeeOther {
			t.Errorf("another account's %s: %d", path, r.code)
		}
	}
}

// The page behind a popup is dimmed until the account chooses otherwise,
// and a backup keeps the choice.
func TestBackdrop(t *testing.T) {
	s, _ := newServer(t)
	h := s.Handler()
	if page := get(t, h, "/settings").body; !strings.Contains(page, `name="backdrop" value="dim" checked`) {
		t.Error("Dim should be chosen to begin with")
	}
	for _, v := range []string{"off", "dim", "blur"} {
		if r := post(t, h, "/settings", url.Values{"backdrop": {v}}); message(r) != "Settings applied." {
			t.Errorf("%s: %q", v, message(r))
		}
		if page := get(t, h, "/feeds").body; !strings.Contains(page, `data-backdrop="`+v+`">`) {
			t.Errorf("pages should have %s", v)
		}
	}
	if r := post(t, h, "/settings", url.Values{"backdrop": {"both"}}); message(r) != `Choose "Off", "Blur" or "Dim".` {
		t.Errorf("unknown choice: %q", message(r))
	}
	backup := get(t, h, "/account/export?part=settings").body
	if !strings.Contains(backup, `"backdrop": "blur"`) {
		t.Errorf("backup: %s", backup)
	}
	post(t, h, "/settings", url.Values{"backdrop": {"off"}})
	postConfig(t, h, backup)
	if page := get(t, h, "/feeds").body; !strings.Contains(page, `data-backdrop="blur">`) {
		t.Error("restoring the backup should bring Blur back")
	}
	if r := postConfig(t, h, `{"version": 1, "settings": {"backdrop": "both"}}`); !strings.Contains(message(r), `backdrop should be "off", "blur" or "dim"`) {
		t.Errorf("bad backup: %q", message(r))
	}
}
