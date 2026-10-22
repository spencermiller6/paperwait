package web

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/digest"
	"myfeed/internal/fetch"
	"myfeed/internal/opml"
	"myfeed/internal/pipeline"
	"myfeed/internal/store"
)

func newServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	s, st, _ := newServerAt(t, filepath.Join(t.TempDir(), "test.db"))
	return s, st
}

// newServerAt is newServer with its database at path, and another
// connection to it for tests to change what the store doesn't let them.
func newServerAt(t *testing.T, path string) (*Server, *store.Store, *sql.DB) {
	t.Helper()
	st, err := store.Open(context.Background(), path)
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
	p := &pipeline.Pipeline{
		Store:     st,
		Fetcher:   fetch.New(),
		Deliverer: deliver.File{Dir: t.TempDir()},
		Log:       log,
	}
	return &Server{Store: st, Pipeline: p, Log: log}, st, db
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
	_, rest, ok := strings.Cut(r.body, `<p class="error">`)
	if !ok {
		return ""
	}
	msg, _, _ := strings.Cut(rest, "</p>")
	return html.UnescapeString(msg)
}

// message returns the notice or error carried by a redirect.
func message(r response) string {
	u, _ := url.Parse(r.location)
	q := u.Query()
	return q.Get("msg") + q.Get("err")
}

func TestEditions(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	if r := get(t, h, "/"); r.code != 200 || !strings.Contains(r.body, "No editions yet") {
		t.Errorf("empty index: code=%d body=%q", r.code, r.body)
	}

	f, _ := st.CreateFeed(ctx, "Morning <Post>", "", "UTC")
	path := filepath.Join(t.TempDir(), "edition.html")
	os.WriteFile(path, []byte("<h1>the paper</h1>"), 0o644)
	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	id, err := st.AddEdition(ctx, store.Edition{Series: f.ID, FeedName: f.Name, Timezone: f.Timezone, Destination: path,
		BlockEnd: day(20), Period: store.Period{End: day(20)}})
	if err != nil {
		t.Fatal(err)
	}
	goneID, err := st.AddEdition(ctx, store.Edition{Series: f.ID, FeedName: f.Name, Timezone: f.Timezone,
		Destination: filepath.Join(t.TempDir(), "deleted.html"), BlockEnd: day(21), Period: store.Period{End: day(21)}})
	if err != nil {
		t.Fatal(err)
	}

	// By feed, the first time: one row for the feed.
	r := get(t, h, "/")
	if r.code != 200 || !strings.Contains(r.body, `href="/?series=`+itoa(f.ID)+`"`) || !strings.Contains(r.body, "2 editions") ||
		strings.Contains(r.body, "/editions/"+itoa(id)) {
		t.Errorf("index by feed: code=%d body=%q", r.code, r.body)
	}
	if !strings.Contains(r.body, "Morning &lt;Post&gt;") {
		t.Error("feed name should be HTML-escaped on the index")
	}
	// All editions, which is remembered.
	req := httptest.NewRequest("GET", "/?view=all", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `href="/editions/`+itoa(id)+`"`) || !strings.Contains(rec.Body.String(), `aria-current="page">All editions`) {
		t.Errorf("all editions: %s", rec.Body.String())
	}
	req = httptest.NewRequest("GET", "/", nil)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(c)
	}
	if r := do(t, h, req); !strings.Contains(r.body, `href="/editions/`+itoa(id)+`"`) {
		t.Errorf("the archive should remember all editions: %s", r.body)
	}

	if r := get(t, h, "/editions/"+itoa(id)); r.code != 200 || !strings.HasSuffix(r.body, "</p>\n<h1>the paper</h1>") ||
		!strings.Contains(r.body, `href="/?series=`+itoa(f.ID)+`"`) || !strings.Contains(r.body, `href="/editions/`+itoa(goneID)+`" rel="next"`) {
		t.Errorf("edition: code=%d body=%q", r.code, r.body)
	}
	if r := get(t, h, "/editions/"+itoa(goneID)); r.code != http.StatusGone {
		t.Errorf("deleted file: code=%d, want 410", r.code)
	}
	for _, p := range []string{"/editions/999", "/editions/abc", "/nope", "/feeds/999", "/feeds/abc"} {
		if r := get(t, h, p); r.code != 404 {
			t.Errorf("%s: code=%d, want 404", p, r.code)
		}
	}
}

func TestEditionsOutliveFeeds(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	dir := s.Pipeline.Deliverer.(deliver.File).Dir

	f, _ := st.CreateFeed(ctx, "Morning", "", "UTC")
	other, _ := st.CreateFeed(ctx, "Evening", "", "UTC")
	block := time.Date(2026, 10, 20, 6, 0, 0, 0, time.UTC)
	edition := func(feed store.Feed, name string) (int64, string) {
		base := filepath.Join(dir, name)
		os.WriteFile(base+".html", []byte("<h1>"+name+"</h1>"), 0o644)
		os.WriteFile(base+".txt", []byte(name), 0o644)
		block = block.Add(24 * time.Hour)
		id, err := st.AddEdition(ctx, store.Edition{Series: feed.ID, FeedName: feed.Name, Timezone: feed.Timezone,
			Destination: base + ".html", BlockEnd: block, Period: store.Period{End: block}})
		if err != nil {
			t.Fatal(err)
		}
		return id, base
	}
	keep, _ := edition(f, "keep")
	drop, dropBase := edition(f, "drop")
	edition(other, "other")

	if r := post(t, h, "/feeds/"+itoa(f.ID)+"/delete", nil); r.code != http.StatusSeeOther {
		t.Fatalf("delete feed: code=%d", r.code)
	}
	r := get(t, h, "/?series="+itoa(f.ID))
	if r.code != 200 || !strings.Contains(r.body, "/editions/"+itoa(keep)) || strings.Contains(r.body, "Evening") {
		t.Errorf("a deleted feed's editions, by name: code=%d body=%q", r.code, r.body)
	}
	if r := get(t, h, "/editions/"+itoa(keep)); r.code != 200 || !strings.HasSuffix(r.body, "<h1>keep</h1>") {
		t.Errorf("a deleted feed's edition: code=%d body=%q", r.code, r.body)
	}

	r = post(t, h, "/editions/"+itoa(drop)+"/delete", url.Values{"series": {itoa(f.ID)}})
	if r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, "/?series="+itoa(f.ID)+"&msg=") {
		t.Errorf("delete edition: code=%d location=%q", r.code, r.location)
	}
	if _, err := st.GetEdition(ctx, drop); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted edition still listed: %v", err)
	}
	for _, ext := range []string{".html", ".txt"} {
		if _, err := os.Stat(dropBase + ext); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s file left behind: %v", ext, err)
		}
	}
	if r := post(t, h, "/editions/"+itoa(drop)+"/delete", nil); r.code != 404 {
		t.Errorf("deleting twice: code=%d, want 404", r.code)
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
	r := postFile(t, h, "/feeds", url.Values{"name": {"Morning"}, "frequency": {"daily"}, "time": {"06:00"}, "timezone": {"America/New_York"}}, opml)
	f, err := st.GetFeed(ctx, "Morning")
	if err != nil {
		t.Fatalf("create: %v (response %+v)", err, r)
	}
	if f.Schedule != "0 6 * * *" || f.Timezone != "America/New_York" {
		t.Errorf("created schedule = %q in %q", f.Schedule, f.Timezone)
	}
	path := "/feeds/" + itoa(f.ID)
	if r.code != http.StatusSeeOther || !strings.HasPrefix(r.location, path) || message(r) != "Created Morning. Imported 1 new sources." {
		t.Errorf("create: %+v", r)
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
		{url.Values{"name": {"Bad"}, "frequency": {"daily"}, "time": {"06:00"}, "timezone": {"Mars/Base"}}, "", "Invalid timezone"},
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
	r = postFile(t, h, "/feeds", url.Values{"name": {"Kept"}, "frequency": {"monthly"}, "time": {"08:15"}, "timezone": {"Asia/Tokyo"}}, "")
	for _, want := range []string{`name="name" value="Kept"`, `value="monthly" class="timed" checked`,
		`name="time" value="08:15"`, `<option value="Asia/Tokyo" selected>`} {
		if !strings.Contains(r.body, want) {
			t.Errorf("re-shown form should contain %q", want)
		}
	}

	// Feeds list and feed page.
	if r := get(t, h, "/feeds"); !strings.Contains(r.body, `href="`+path+`"`) || !strings.Contains(r.body, `href="`+path+`/settings"`) ||
		!strings.Contains(r.body, "Daily at 06:00 · next ") {
		t.Errorf("feeds page: %s", r.body)
	}
	if r := get(t, h, path); r.code != 200 || !strings.Contains(r.body, rss.URL+"/a.xml") || !strings.Contains(r.body, path+"/settings") {
		t.Errorf("feed page: code=%d", r.code)
	}

	// Edit: rename, reschedule, and import more sources in one go.
	other, _ := st.CreateFeed(ctx, "Evening", "", "UTC")
	if r := postFile(t, h, path, url.Values{"name": {"Evening"}}, ""); !strings.Contains(formError(r), "already a feed") {
		t.Errorf("rename onto another feed: %q", formError(r))
	}
	st.DeleteFeed(ctx, other.ID)
	r = postFile(t, h, path, url.Values{"name": {"Breakfast"}, "frequency": {"weekly"}, "time": {"07:30"}, "weekday": {"3", "1"},
		"monthday": {"15"}, "cron": {"ignored"}, "timezone": {"Europe/Paris"}}, opml)
	if r.location != path+"?msg=Saved.+Imported+0+new+sources+%281+already+present%29." {
		t.Errorf("edit: %+v", r)
	}
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Name != "Breakfast" || got.Schedule != "30 7 * * 1,3" || got.Timezone != "Europe/Paris" {
		t.Errorf("edit not saved: %+v", got)
	}
	edit := get(t, h, path+"/settings").body
	for _, want := range []string{
		`name="name" value="Breakfast"`,
		`value="weekly" class="timed" checked`,
		`name="weekday" value="1" checked`,
		`name="weekday" value="3" checked`,
		`name="time" value="07:30"`,
		`<option value="Europe/Paris" selected>`,
		"Now: Every Mon, Wed at 07:30. Coming up (Europe/Paris)",
		`action="` + path + `/delete"`,
	} {
		if !strings.Contains(edit, want) {
			t.Errorf("settings page should contain %q", want)
		}
	}
	if strings.Contains(edit, `name="weekday" value="2" checked`) {
		t.Error("Tuesday should not be checked")
	}
	postFile(t, h, path, url.Values{"name": {"Morning"}, "frequency": {"daily"}, "time": {"05:15"}, "timezone": {"UTC"}}, "")
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Name != "Morning" || got.Schedule != "15 5 * * *" || got.Timezone != "UTC" {
		t.Errorf("daily not saved: %+v", got)
	}
	// Without a frequency or time, a feed comes out daily at 06:00.
	postFile(t, h, path, url.Values{"name": {"Morning"}, "timezone": {"UTC"}}, "")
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

	// Fetch, preview, publish.
	if r := post(t, h, path+"/fetch", nil); message(r) != "Fetched 2 sources, 1 new items." {
		t.Errorf("fetch: %q", message(r))
	}
	if r := post(t, h, "/fetch", nil); r.location != "/feeds?msg=Fetched+2+sources%2C+0+new+items." {
		t.Errorf("fetch all: %q", r.location)
	}
	r = post(t, h, path+"/preview", nil)
	if r.code != 200 || !strings.Contains(r.body, "a story") || !strings.Contains(r.body, "b story") {
		t.Errorf("preview: code=%d body=%q", r.code, r.body)
	}
	if ds, _ := st.ListEditions(ctx, 10, 0); len(ds) != 0 {
		t.Error("preview must not record a delivery")
	}
	r = post(t, h, path+"/publish", nil)
	ds, _ := st.ListEditions(ctx, 10, 0)
	if len(ds) != 1 || r.location != "/editions/"+itoa(ds[0].ID) || ds[0].ItemCount != 2 {
		t.Fatalf("publish: %+v, deliveries %+v", r, ds)
	}
	if r := get(t, h, r.location); !strings.Contains(r.body, "a story") {
		t.Error("published edition should be viewable")
	}
	// Publishing again within the block replaces the early edition.
	r = post(t, h, path+"/publish", nil)
	if again, _ := st.ListEditions(ctx, 10, 0); len(again) != 1 || r.location != "/editions/"+itoa(again[0].ID) || again[0].ID == ds[0].ID {
		t.Errorf("second publish: %+v, editions %+v", r, again)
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
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	local, _ := st.CreateSection(ctx, f.ID, news.ID, "Local")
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
		`<option value="` + itoa(local.ID) + `" selected>News / Local</option>`, `placeholder="Default (10)"`, "Add source</button>"} {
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
		{url.Values{"title": {"Kept"}}, "A source needs a feed URL."},
		{url.Values{"url": {"not a url"}}, `"not a url" isn't a web address`},
		{url.Values{"url": {a}, "site": {"ftp://x"}}, `The website "ftp://x" should start with http://`},
		{url.Values{"url": {a}, "max_per_source": {"0"}}, "Stories per source should be a whole number"},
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

	// Adding fetches the source and goes back to it on the feed page.
	r := post(t, h, path+"/sources", url.Values{"url": {a}, "section": {itoa(local.ID)}, "max_per_source": {"3"}})
	srcs, _ := st.ListSources(ctx, f.ID)
	if len(srcs) != 1 || r.location != path+"?msg=Added+a+blog+%281+new+story%29.#source-"+itoa(srcs[0].ID) {
		t.Fatalf("add: %+v, sources %+v", r, srcs)
	}
	if g := srcs[0]; g.SectionName() != "News / Local" || g.MaxPerSource != 3 || g.FeedTitle != "a blog" || g.SiteURL != "https://example.com/a/" {
		t.Errorf("added: %+v", g)
	}
	if r := post(t, h, path+"/sources", url.Values{"url": {a}}); formError(r) != "That source is already in this feed." {
		t.Errorf("duplicate: %q", formError(r))
	}
	st.AddSource(ctx, f.ID, store.SourceFields{URL: b})
	srcs, _ = st.ListSources(ctx, f.ID)
	ka := itoa(srcs[0].ID)

	// Each source on the feed page has its own page.
	if feedPage := get(t, h, path).body; !strings.Contains(feedPage, `<li class="row" data-source="`+ka+`" id="source-`+ka+`">`) ||
		!strings.Contains(feedPage, `href="`+path+`/sources/`+ka+`">Edit</a>`) || strings.Contains(feedPage, "/sources/remove") {
		t.Error("feed page should link each source to its page, with no Remove")
	}
	edit := get(t, h, path+"/sources/"+ka).body
	for _, want := range []string{`<h1>a blog</h1>`, `name="url" value="` + a + `"`, `placeholder="a blog"`,
		`name="max_per_source" value="3"`, `action="` + path + `/sources/` + ka + `/delete"`, "fetched "} {
		if !strings.Contains(edit, want) {
			t.Errorf("source page should contain %q", want)
		}
	}
	if r := get(t, h, path+"/sources/999"); r.code != 404 {
		t.Errorf("missing source: %d", r.code)
	}
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")
	if r := get(t, h, "/feeds/"+itoa(other.ID)+"/sources/"+ka); r.code != 404 {
		t.Errorf("another feed's source: %d", r.code)
	}

	// Saving without a new address doesn't fetch; a new address does.
	r = post(t, h, path+"/sources/"+ka, url.Values{"url": {a}, "title": {"Alpha"}})
	if message(r) != "Saved Alpha." || !strings.HasSuffix(r.location, "#source-"+ka) {
		t.Errorf("save: %q %s", message(r), r.location)
	}
	if g, _ := s.sourceByURL(httptest.NewRequest("GET", "/", nil), f, a); g.Title != "Alpha" || g.SectionID != 0 || g.MaxPerSource != 0 {
		t.Errorf("saved: %+v", g)
	}
	if r := post(t, h, path+"/sources/"+ka, url.Values{"url": {b}}); formError(r) != "Another source in this feed already has that feed URL." {
		t.Errorf("clash: %q", formError(r))
	}
	if r := post(t, h, path+"/sources/"+ka, url.Values{"url": {c}, "title": {"Alpha"}}); message(r) != "Saved Alpha (1 new story)." {
		t.Errorf("new address: %q", message(r))
	}
	if g, _ := s.sourceByURL(httptest.NewRequest("GET", "/", nil), f, c); g.FeedTitle != "c blog" {
		t.Errorf("new address should be fetched: %+v", g)
	}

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
	if err != nil || doc.Body.Count() != 1 || doc.Body.Subs[0].URL != b || len(doc.Body.Folders) != 1 || doc.Body.Folders[0].Folders[0].Title != "Local" {
		t.Errorf("opml export: %+v %v", doc, err)
	}
}

func TestSectionsCRUD(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	path := "/feeds/" + itoa(f.ID)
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
	post(t, h, path+"/sections", url.Values{"name": {"Go"}, "parent": {itoa(tech)}})
	post(t, h, path+"/sections", url.Values{"name": {"News"}})
	golang, news := ids()["Go"], ids()["News"]
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://go/feed", Title: "Go Blog", SectionID: golang})

	for _, tt := range []struct {
		path string
		form url.Values
		want string
	}{
		{"/sections", url.Values{"name": {""}}, "A section needs a name."},
		{"/sections", url.Values{"name": {"tech"}}, `There's already a section called "tech" there.`},
		{"/sections", url.Values{"name": {"X"}, "parent": {"999"}}, "That section no longer exists."},
		{"/sections/" + itoa(tech), url.Values{"name": {"Tech"}, "parent": {itoa(golang)}}, "A section can't go inside itself"},
		{"/sections/" + itoa(golang), url.Values{"name": {"News"}, "parent": {""}}, `There's already a section called "News" there.`},
	} {
		if r := post(t, h, path+tt.path, tt.form); !strings.HasPrefix(message(r), tt.want) {
			t.Errorf("%s %v: got %q, want %q", tt.path, tt.form, message(r), tt.want)
		}
	}

	// The feed page shows the outline, with each section's controls.
	page := get(t, h, path).body
	for _, want := range []string{
		`id="section-` + itoa(tech) + `"`,
		`<h3 class="grow">Go <span class="meta count">· 1 source</span></h3>`,
		`<option value="` + itoa(golang) + `">Inside Tech / Go</option>`,
		`Deletes the 1 section inside it too.`,
		`moved up to Tech.`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("feed page should contain %q", want)
		}
	}
	// Tech can't be moved into itself or Go, only to the top or into News.
	_, techEdit, _ := strings.Cut(page, `id="parent-`+itoa(tech)+`"`)
	techEdit, _, _ = strings.Cut(techEdit, "</select>")
	if strings.Contains(techEdit, "Tech / Go") || !strings.Contains(techEdit, ">News</option>") {
		t.Errorf("Tech's parent choices: %s", techEdit)
	}

	// Rename and move Go into News, reorder, then delete News.
	if r := post(t, h, path+"/sections/"+itoa(golang), url.Values{"name": {"Golang"}, "parent": {itoa(news)}}); message(r) != "Saved section Golang." {
		t.Errorf("update: %q", message(r))
	}
	if srcs, _ := st.ListSources(ctx, f.ID); srcs[0].SectionName() != "News / Golang" {
		t.Errorf("after move: %q", srcs[0].SectionName())
	}
	post(t, h, path+"/sections/"+itoa(news)+"/move", url.Values{"dir": {"up"}})
	secs, _ := st.ListSections(ctx, f.ID)
	if top := store.BuildOutline(secs, nil).Children; top[0].Section.Name != "News" {
		t.Errorf("News should be first: %+v", secs)
	}
	if r := post(t, h, path+"/sections/"+itoa(news)+"/delete", nil); message(r) != "Deleted section News." {
		t.Errorf("delete: %q", message(r))
	}
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 1 || srcs[0].SectionID != 0 {
		t.Errorf("source should move to the top: %+v", srcs)
	}
	if got := ids(); len(got) != 1 || got["Tech"] == 0 {
		t.Errorf("only Tech should be left: %v", got)
	}

	// Another feed's sections aren't reachable through this one.
	other, _ := st.CreateFeed(ctx, "Other", "", "UTC")
	if r := post(t, h, "/feeds/"+itoa(other.ID)+"/sections/"+itoa(tech)+"/delete", nil); r.code != http.StatusNotFound {
		t.Errorf("cross-feed delete: code %d", r.code)
	}
}

func TestMoveSource(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a"})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://b", SectionID: news.ID})
	srcs, _ := st.ListSources(ctx, f.ID)
	a, b := itoa(srcs[0].ID), itoa(srcs[1].ID)
	path := "/feeds/" + itoa(f.ID)

	page := get(t, h, path).body
	for _, want := range []string{`data-move="` + path + `/sources/move"`, `<ul class="rows" data-section="0"><li class="row" data-source="` + a + `" id="source-` + a + `">`,
		`<ul class="rows" data-section="` + itoa(news.ID) + `">`, `aria-label="Move http://a"`} {
		if !strings.Contains(page, want) {
			t.Errorf("feed page should contain %q", want)
		}
	}

	if r := post(t, h, path+"/sources/move", url.Values{"source": {a}, "section": {itoa(news.ID)}, "before": {b}}); r.code != http.StatusNoContent {
		t.Fatalf("move: code %d %s", r.code, r.body)
	}
	if got, _ := st.ListSources(ctx, f.ID); got[0].URL != "http://a" || got[0].SectionID != news.ID || got[1].URL != "http://b" {
		t.Errorf("after move: %+v", got)
	}
	// The top list is empty now, but still there to drop into.
	if page := get(t, h, path).body; !strings.Contains(page, `<ul class="rows" data-section="0"></ul>`) {
		t.Error("an empty list should still be rendered, with no whitespace")
	}
	for _, tt := range []struct {
		form url.Values
		code int
	}{
		{url.Values{"source": {"x"}}, http.StatusBadRequest},
		{url.Values{"source": {a}, "before": {"x"}}, http.StatusBadRequest},
		{url.Values{"source": {"999"}}, http.StatusConflict},
		{url.Values{"source": {a}, "before": {b}}, http.StatusConflict}, // b isn't at the top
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
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.CreateSection(ctx, f.ID, 0, "Zed")
	st.CreateSection(ctx, f.ID, 0, "Alpha")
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
	if !strings.Contains(page, "data-move=") || !strings.Contains(page, `title="Move up"`) {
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
	if strings.Contains(page, "data-move=") || strings.Contains(page, `title="Move up"`) {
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
	// Sources can be kept in the order of any field; sections only by name.
	fields, _ := st.ListFields(ctx)
	byAuthor := string(store.SortByField(fields[0].ID))
	if form := get(t, h, path+"/settings").body; !strings.Contains(form, `<option value="`+byAuthor+`" >Author, then name</option>`) {
		t.Error("the sources menu should offer each field")
	}
	if r := save(byAuthor, ""); r.code != http.StatusSeeOther {
		t.Errorf("sources by author: code %d, error %q", r.code, formError(r))
	}
	if r := save("", byAuthor); r.code != http.StatusUnprocessableEntity || !strings.Contains(formError(r), "no order called") {
		t.Errorf("sections by author: code %d, error %q", r.code, formError(r))
	}
	if r := save("field:999", ""); formError(r) != "That field no longer exists; pick another order." {
		t.Errorf("a deleted field: code %d, error %q", r.code, formError(r))
	}
	if r := save("newest", ""); r.code != http.StatusUnprocessableEntity || !strings.Contains(formError(r), "no order called") {
		t.Errorf("unknown order: code %d, error %q", r.code, formError(r))
	}
}

func TestLayout(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	fields, _ := st.ListFields(ctx)
	byAuthor := string(store.GroupByField(fields[0].ID))
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	news, _ := st.CreateSection(ctx, f.ID, 0, "News")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a", Title: "Able", SectionID: news.ID,
		Values: map[int64]string{fields[0].ID: "Zoe"}})
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://b", Title: "Bravo"})
	path := feedPath(f)
	save := func(layout string) response {
		return postFile(t, h, path, url.Values{"name": {"F"}, "frequency": {"daily"}, "layout": {layout}}, "")
	}

	if form := get(t, h, path+"/settings").body; !strings.Contains(form, `<option value="" selected>Sections</option>`) ||
		!strings.Contains(form, `<option value="`+byAuthor+`" >Author</option>`) {
		t.Error("the layout menu should offer sections and each field, with sections chosen")
	}
	// The page script locks the groups' order while grouping by a field.
	if form := get(t, h, path+"/settings").body; !strings.Contains(form, `<label for="layout">Group by</label>`) ||
		!strings.Contains(form, `name="sort_sections" class="narrow" data-locked-by="layout">`) {
		t.Error("the groups' order should be tied to the layout menu")
	}
	if r := save(byAuthor); r.code != http.StatusSeeOther {
		t.Fatalf("save: code %d %s", r.code, formError(r))
	}
	if form := get(t, h, path+"/settings").body; !strings.Contains(form, `<option value="`+byAuthor+`" selected>Author</option>`) {
		t.Error("the layout menu should show the saved layout")
	}
	page := get(t, h, path).body
	for _, want := range []string{"Grouped by Author", `<h3 class="grow">Zoe`, `<span class="muted">Other</span>`} {
		if !strings.Contains(page, want) {
			t.Errorf("grouped page should contain %q", want)
		}
	}
	// Sections aren't shown or managed, nothing can be dragged, and a source
	// doesn't repeat the value its heading shows.
	for _, unwanted := range []string{`Able <span class="meta">· Zoe`, `id="section-` + itoa(news.ID) + `"`, `action="` + path + `/sections"`, "data-move="} {
		if strings.Contains(page, unwanted) {
			t.Errorf("grouped page shouldn't contain %q", unwanted)
		}
	}

	for layout, want := range map[string]string{"field:999": "That field no longer exists; pick another layout.",
		"author": `There's no layout called "author".`} {
		if r := save(layout); r.code != http.StatusUnprocessableEntity || formError(r) != want {
			t.Errorf("%s: code %d, error %q", layout, r.code, formError(r))
		}
	}
	// Back to sections, which were kept.
	save("")
	if page := get(t, h, path).body; !strings.Contains(page, `id="section-`+itoa(news.ID)+`"`) || strings.Contains(page, "Grouped by") {
		t.Error("switching back should show the sections again")
	}
}

func TestSourceFields(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	fields, _ := st.ListFields(ctx)
	author := fields[0]
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a", Title: "How Money Works"})
	srcs, _ := st.ListSources(ctx, f.ID)
	st.RecordFetch(ctx, srcs[0].ID, "", "Reported", "", nil)
	path := sourcePath(f, srcs[0].ID)
	box := "field-" + itoa(author.ID)

	// The author the feed reports shows until the user gives one.
	if page := get(t, h, path).body; !strings.Contains(page, `<label for="`+box+`">Author</label>`) ||
		!strings.Contains(page, `name="`+box+`" value="" placeholder="Reported"`) {
		t.Error("the source page should have an Author box, with the feed's author as a placeholder")
	}
	if page := get(t, h, feedPath(f)).body; !strings.Contains(page, `How Money Works <span class="meta">· Reported</span>`) {
		t.Error("the feed page should show the feed's author")
	}

	// Saving gives the source its own value, and can add a field at the same time.
	save := func(form url.Values) response {
		form.Set("url", "http://a")
		form.Set("title", "How Money Works")
		return post(t, h, path, form)
	}
	if r := save(url.Values{box: {" Mine "}, "new_field": {"Release day"}, "new_value": {"Friday"}}); r.code != http.StatusSeeOther {
		t.Fatalf("save: code %d %s", r.code, formError(r))
	}
	fields, _ = st.ListFields(ctx)
	if len(fields) != 2 || fields[1].Name != "Release day" {
		t.Fatalf("fields: %+v", fields)
	}
	day := fields[1]
	if srcs, _ = st.ListSources(ctx, f.ID); srcs[0].Values[author.ID] != "Mine" || srcs[0].Values[day.ID] != "Friday" ||
		srcs[0].FeedAuthor != "Reported" {
		t.Errorf("saved: %+v", srcs[0])
	}
	if page := get(t, h, feedPath(f)).body; !strings.Contains(page, `How Money Works <span class="meta">· Mine</span> <span class="meta">· Friday</span>`) {
		t.Error("the feed page should show every field's value, in order")
	}
	// Adding a field that exists, in another case, sets its value instead.
	save(url.Values{"new_field": {"release DAY"}, "new_value": {"Monday"}})
	if fields, _ = st.ListFields(ctx); len(fields) != 2 {
		t.Errorf("an existing field was added again: %+v", fields)
	}
	if srcs, _ = st.ListSources(ctx, f.ID); len(srcs[0].Values) != 1 || srcs[0].Values[day.ID] != "Monday" {
		t.Errorf("after setting an existing field: %+v", srcs[0].Values)
	}
	r := save(url.Values{"new_value": {"Orphan"}, box: {"Kept"}})
	if r.code != http.StatusUnprocessableEntity || formError(r) != "Give the new field a name." ||
		!strings.Contains(r.body, `value="Kept"`) || !strings.Contains(r.body, `value="Orphan"`) {
		t.Errorf("a value with no field name: code %d, error %q", r.code, formError(r))
	}
}

func TestFieldSettings(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	fields, _ := st.ListFields(ctx)
	author := fields[0]
	f, _ := st.CreateFeed(ctx, "F", "", "UTC")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a", Values: map[int64]string{author.ID: "Ann"}})

	page := get(t, h, "/settings").body
	for _, want := range []string{`<h2 id="fields">Fields</h2>`, `id="field-` + itoa(author.ID) + `"`,
		"1 source has a value · shows the feed&#39;s own author when a source has none"} {
		if !strings.Contains(page, want) {
			t.Errorf("settings should contain %q", want)
		}
	}
	if strings.Contains(page, "Add Author back") {
		t.Error("Author is there, so there's nothing to add back")
	}

	for _, tt := range []struct {
		path string
		form url.Values
		want string
	}{
		{"/settings/fields", url.Values{"name": {" "}}, "A field needs a name."},
		{"/settings/fields", url.Values{"name": {"author"}}, `There's already a field called "author".`},
		{"/settings/fields", url.Values{"name": {"Day"}}, "Added the field Day."},
		{"/settings/fields/" + itoa(author.ID), url.Values{"name": {"day"}}, `There's already a field called "day".`},
		{"/settings/fields/" + itoa(author.ID), url.Values{"name": {"Creator"}}, "Renamed Author to Creator."},
	} {
		if r := post(t, h, tt.path, tt.form); message(r) != tt.want {
			t.Errorf("%s %v: %q, want %q", tt.path, tt.form, message(r), tt.want)
		}
	}
	post(t, h, "/settings/fields/"+itoa(author.ID)+"/move", url.Values{"dir": {"down"}})
	if fields, _ = st.ListFields(ctx); fields[0].Name != "Day" || fields[1].Name != "Creator" {
		t.Errorf("after move: %+v", fields)
	}
	if r := post(t, h, "/settings/fields/999/delete", nil); r.code != http.StatusNotFound {
		t.Errorf("deleting a missing field: code %d", r.code)
	}
	if r := post(t, h, "/settings/fields/"+itoa(author.ID)+"/delete", nil); message(r) != "Deleted the field Creator." {
		t.Errorf("delete: %q", message(r))
	}
	if page := get(t, h, "/settings").body; !strings.Contains(page, "Add Author back") {
		t.Error("a deleted built-in field should be offered back")
	}
	if r := post(t, h, "/settings/fields/restore", url.Values{"fills": {"author"}}); message(r) != "Added the field Author back." {
		t.Errorf("restore: %q", message(r))
	}
	if r := post(t, h, "/settings/fields/restore", url.Values{"fills": {"mood"}}); r.code != http.StatusBadRequest {
		t.Errorf("restoring an unknown field: code %d", r.code)
	}
}

func TestPerSourceLimits(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()

	// The global setting.
	if page := get(t, h, "/settings").body; !strings.Contains(page, `name="max_per_source" value="10"`) {
		t.Error("settings page should show the default of 10")
	}
	for _, bad := range []string{"", "0", "101", "x"} {
		if r := post(t, h, "/settings", url.Values{"max_per_source": {bad}}); !strings.Contains(message(r), "whole number from 1 to 100") {
			t.Errorf("%q: %q", bad, message(r))
		}
	}
	if r := post(t, h, "/settings", url.Values{"max_per_source": {"6"}}); message(r) != "Saved." {
		t.Fatalf("save settings: %q", message(r))
	}

	// A feed shows the global value as its placeholder until it sets its own.
	if page := get(t, h, "/feeds/new").body; !strings.Contains(page, `placeholder="Default (6)"`) {
		t.Error("new feed form should show the global default")
	}
	postFile(t, h, "/feeds", url.Values{"name": {"F"}, "frequency": {"daily"}, "max_per_source": {"4"}}, "")
	f, err := st.GetFeed(ctx, "F")
	if err != nil || f.MaxPerSource != 4 {
		t.Fatalf("feed: %+v %v", f, err)
	}
	path := "/feeds/" + itoa(f.ID)
	post(t, h, path+"/sources", url.Values{"url": {"http://127.0.0.1:1/a"}, "max_per_source": {"2"}})
	post(t, h, path+"/sources", url.Values{"url": {"http://127.0.0.1:1/b"}})
	srcs, _ := st.ListSources(ctx, f.ID)
	if len(srcs) != 2 || srcs[0].MaxPerSource != 2 || srcs[1].MaxPerSource != 0 {
		t.Fatalf("sources: %+v", srcs)
	}

	if settings := get(t, h, path+"/settings").body; !strings.Contains(settings, `name="max_per_source" value="4"`) {
		t.Error("feed settings should show the feed's own value")
	}
	// A source shows what it would inherit from the feed.
	if page := get(t, h, path+"/sources/"+itoa(srcs[1].ID)).body; !strings.Contains(page, `value="" min="1" max="100" class="short"
               placeholder="Default (4)"`) {
		t.Error("source page should show the feed's value as its placeholder")
	}
	feedPage := get(t, h, path).body
	for _, want := range []string{"up to 4 stories per source", "up to 2 per edition"} {
		if !strings.Contains(feedPage, want) {
			t.Errorf("feed page should contain %q", want)
		}
	}

	// Bad values are reported; clearing the feed's goes back to the global one.
	if r := postFile(t, h, path, url.Values{"name": {"F"}, "frequency": {"daily"}, "max_per_source": {"0"}}, ""); !strings.Contains(formError(r), "Stories per source should be") {
		t.Errorf("bad feed value: %q", formError(r))
	}
	postFile(t, h, path, url.Values{"name": {"F"}, "frequency": {"daily"}}, "")
	post(t, h, path+"/sources/"+itoa(srcs[0].ID), url.Values{"url": {srcs[0].URL}})
	f, _ = st.GetFeed(ctx, "F")
	if srcs, _ := st.ListSources(ctx, f.ID); f.MaxPerSource != 0 || srcs[0].MaxPerSource != 0 {
		t.Errorf("after clearing: feed %d, source %d", f.MaxPerSource, srcs[0].MaxPerSource)
	}
	if feedPage := get(t, h, path).body; !strings.Contains(feedPage, "up to 6 stories per source") {
		t.Error("feed page should fall back to the global setting")
	}
}

// postConfig uploads a configuration file to the settings page.
func postConfig(t *testing.T, h http.Handler, body string) response {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if body != "" {
		fw, _ := mw.CreateFormFile("config", "myfeed.json")
		io.WriteString(fw, body)
	}
	mw.Close()
	req := httptest.NewRequest("POST", "/settings/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return do(t, h, req)
}

func TestConfigFile(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *", "UTC")
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://a/feed", Title: "A"})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/settings/export", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="myfeed-`) ||
		!strings.Contains(rec.Body.String(), `"url": "http://a/feed"`) {
		t.Fatalf("export: %d %v\n%s", rec.Code, rec.Header(), rec.Body)
	}
	exported := rec.Body.String()

	// Settings only leaves the feeds out, and importing it says so.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/settings/export?part=settings", nil))
	settingsOnly := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="myfeed-settings-`) ||
		!strings.Contains(settingsOnly, `"settings"`) || !strings.Contains(settingsOnly, `"name": "Author"`) ||
		strings.Contains(settingsOnly, `"feeds"`) || strings.Contains(settingsOnly, "http://a/feed") {
		t.Errorf("settings-only export: %d %v\n%s", rec.Code, rec.Header(), settingsOnly)
	}
	if r := postConfig(t, h, settingsOnly); message(r) != "Imported: settings, themes, filters and fields; the file has no feeds." {
		t.Errorf("settings-only import: %q", message(r))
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
	r := postConfig(t, h, copied)
	if message(r) != "Imported: 1 feed added, 0 updated; 1 source added, 0 updated." || !strings.HasSuffix(r.location, "#config") {
		t.Errorf("import: %q -> %s", message(r), r.location)
	}
	c, err := st.GetFeed(ctx, "Copy")
	if srcs, _ := st.ListSources(ctx, c.ID); err != nil || c.Schedule != "0 6 * * *" || len(srcs) != 1 || srcs[0].Title != "A" {
		t.Errorf("copy: %+v %+v %v", c, srcs, err)
	}
	settingsPage := get(t, h, "/settings").body
	// Import, then Apply, then the Exports, in that order.
	if !strings.Contains(settingsPage, `data-picker="Import">
      <button data-apply data-busy="Applying…">Apply</button>
      <a class="button secondary" href="/settings/export">Export everything</a>
      <a class="button secondary" href="/settings/export?part=settings">Export settings only</a>`) {
		t.Error("settings page should offer Import, Apply and both Exports together")
	}
	// With JavaScript, file inputs become buttons that all say Import, each
	// under a label saying what kind of file it takes; Apply sends the file,
	// except for CSS, which Import loads into the box. Every settings form is
	// applied with an Apply button.
	for _, want := range []string{
		`<h2 id="config">Backup and restore</h2>`,
		`<label for="config-file">Configuration file (.json)</label>`,
		`id="config-file" name="config" accept=".json,application/json" required
             data-picker="Import">`,
		`<label for="scheme-file">Theme file</label>`,
		`id="scheme-file" name="scheme" accept=".yaml,.yml,application/yaml,text/yaml" required
             data-picker="Import">
      <button data-apply data-busy="Applying…">Apply</button>`,
		`data-picker="Import" data-load-into="custom_css">
      <button data-apply data-busy="Applying…">Apply</button>`,
	} {
		if !strings.Contains(settingsPage, want) {
			t.Errorf("settings page should contain %q", want)
		}
	}
	feedPath := "/feeds/" + itoa(f.ID)
	if page := get(t, h, feedPath+"/settings").body; !strings.Contains(page, `<label for="opml">OPML file (optional)</label>`) ||
		!strings.Contains(page, `data-picker="Import"
             data-chosen="{file} will be imported when you save.">
      <a class="button secondary" href="`+feedPath+`/opml">Export</a>`) {
		t.Error("feed settings should offer Import and Export for OPML")
	}
	if page := get(t, h, "/feeds/new").body; !strings.Contains(page, `will be imported when you create the feed.`) {
		t.Error("a new feed's OPML import happens when it's created")
	}
	if n := strings.Count(settingsPage, `<button data-apply data-busy="Applying…">Apply</button>`); n != 5 {
		t.Errorf("settings page has %d Apply buttons, want 5 (theme, theme file, CSS, editions, configuration)", n)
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

	if r := post(t, h, "/settings/theme", url.Values{"theme": {"dracula"}}); message(r) != "Theme set to Dracula." {
		t.Errorf("choose: %q", message(r))
	}
	if page := get(t, h, "/").body; !strings.Contains(page, "<style>:root { color-scheme: dark; --page: #21222c;") || strings.Contains(page, "@media (prefers") {
		t.Error("pages should use Dracula")
	}
	if r := post(t, h, "/settings/theme", url.Values{"theme": {"nope"}}); message(r) != "That theme no longer exists." {
		t.Errorf("unknown theme: %q", message(r))
	}

	// Import a Base16 scheme: it's added and chosen.
	if r := postUpload(t, h, "/settings/themes", nil, "scheme", "x.yaml", "base00: 123"); !strings.HasPrefix(message(r), "That isn't a theme myfeed can use: the scheme has no name") {
		t.Errorf("bad scheme: %q", message(r))
	}
	if r := postUpload(t, h, "/settings/themes", nil, "scheme", "night-owl.yaml", testScheme); message(r) != "Imported Night Owl and switched to it." {
		t.Fatalf("import: %q", message(r))
	}
	if set, _ := st.GetSettings(ctx); set.Theme != "night-owl" {
		t.Errorf("chosen theme %q", set.Theme)
	}
	if page := get(t, h, "/").body; !strings.Contains(page, "--paper: #011627;") || !strings.Contains(page, "--primary: #82aaff;") {
		t.Error("pages should use the imported theme")
	}
	settings = get(t, h, "/settings").body
	if !strings.Contains(settings, `value="night-owl" checked`) || !strings.Contains(settings, `form="delete-theme-night-owl"`) ||
		!strings.Contains(settings, `By Owl`) || strings.Contains(settings, `form="delete-theme-dracula"`) {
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

	// Custom CSS goes after everything else, from the box or a file.
	if r := postUpload(t, h, "/settings/css", url.Values{"custom_css": {":root { --ink: #123456; }\r\n"}}, "", "", ""); message(r) != "Custom CSS applied." {
		t.Errorf("save css: %q", message(r))
	}
	page = get(t, h, "/").body
	if i, j := strings.Index(page, "--font-ui: Helvetica"), strings.Index(page, "<style>:root { --ink: #123456; }</style>"); i < 0 || j < i {
		t.Error("custom CSS should come after the main stylesheet")
	}
	postUpload(t, h, "/settings/css", url.Values{"custom_css": {"ignored"}}, "css_file", "my.css", `a::after { content: "</b>" }`)
	if page := get(t, h, "/").body; !strings.Contains(page, `<style>a::after { content: "<\/b>" }</style>`) {
		t.Error("a file should replace the box, with </ kept inside the style element")
	}
	if r := postUpload(t, h, "/settings/css", url.Values{"custom_css": {"</STYLE><script>"}}, "", "", ""); message(r) != "The CSS can't contain </style>." {
		t.Errorf("style break-out: %q", message(r))
	}
	if r := postUpload(t, h, "/settings/css", url.Values{"custom_css": {"  "}}, "", "", ""); message(r) != "Custom CSS removed." {
		t.Errorf("clear css: %q", message(r))
	}
	// Changing appearance leaves other settings alone.
	if set, _ := st.GetSettings(ctx); set.MaxPerSource != 10 || set.CustomCSS != "" {
		t.Errorf("settings: %+v", set)
	}
	post(t, h, "/settings", url.Values{"max_per_source": {"4"}})
	if set, _ := st.GetSettings(ctx); set.Theme != "auto" || set.MaxPerSource != 4 {
		t.Errorf("saving editions settings changed the theme: %+v", set)
	}
}

func TestFilters(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "NFL", "", "UTC")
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
	contains("Filters page", get(t, h, "/settings/filters").body, `<a href="/settings" class="current">Settings</a>`, "Hide YouTube Shorts",
		`· off by default · not on anywhere`, `Hides stories whose link contains &#34;youtube.com/shorts/&#34;`,
		`href="/settings/filters/`+shorts+`">Edit</a>`, `href="/settings/filters/new">+ Add filter</a>`)
	// Settings shows only the filters on by default, and links to the list.
	contains("settings page", get(t, h, "/settings").body, `<h2 id="filters">Filters</h2>`, "No filters are on by default.",
		`href="/settings/filters">Manage filters</a>`)

	// Switch it on for everything.
	contains("filter page", get(t, h, "/settings/filters/"+shorts).body, `<h1>Hide YouTube Shorts</h1>`, `back to <a href="/settings/filters">Filters</a>`,
		`value="hide" checked`, `<option value="link" selected>`, `name="pattern" value="youtube.com/shorts/"`,
		"On by default, everywhere", "not on anywhere yet")
	shortsForm := url.Values{"name": {"Hide YouTube Shorts"}, "action": {"hide"}, "field": {"link"}, "match": {"contains"},
		"pattern": {"youtube.com/shorts/"}, "enabled": {"on"}}
	if r := post(t, h, "/settings/filters/"+shorts, shortsForm); message(r) != "Saved the Hide YouTube Shorts filter." || r.location != "/settings/filters?msg=Saved+the+Hide+YouTube+Shorts+filter." {
		t.Errorf("save: %q %s", message(r), r.location)
	}

	contains("settings page", get(t, h, "/settings").body, `On by default: <a href="/settings/filters/`+shorts+`">Hide YouTube Shorts</a></p>`)

	// Problems come back on the form.
	for _, tt := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"name": {""}, "action": {"hide"}, "field": {"link"}, "match": {"contains"}, "pattern": {"x"}}, "A filter needs a name."},
		{url.Values{"name": {"x"}, "action": {"hide"}, "field": {"link"}, "match": {"contains"}, "pattern": {" "}}, "A filter needs some text to look for."},
		{url.Values{"name": {"hide youtube shorts"}, "action": {"hide"}, "field": {"link"}, "match": {"contains"}, "pattern": {"x"}}, `There's already a filter called "hide youtube shorts". Filter names are shared`},
		{url.Values{"name": {"x"}, "action": {"hide"}, "field": {"summary"}, "match": {"regex"}, "pattern": {"(sponsor"}}, `"(sponsor" isn't a regular expression myfeed understands (missing closing )`},
	} {
		if r := post(t, h, "/settings/filters", tt.form); r.code != http.StatusUnprocessableEntity || !strings.HasPrefix(formError(r), tt.want) {
			t.Errorf("%v: %d %q, want %q", tt.form, r.code, formError(r), tt.want)
		}
	}

	// A feed's page lets it choose about the filters on there by default,
	// and links to its own list of filters, for the rest.
	contains("feed settings", get(t, h, path+"/settings").body, `name="filter_`+shorts+`" value="inherit" checked`,
		"Default (on)", "on by default, from Settings", `href="`+path+`/filters">Manage filters</a>`)
	contains("feed's filters", get(t, h, path+"/filters").body, `<h1>Filters for NFL</h1>`, `href="`+path+`/settings#filters">NFL</a>`,
		`action="`+path+`/filters/choices"`, `name="filter_`+shorts+`" value="inherit" checked`, "Default (on)", "on by default, from Settings",
		`href="`+path+`/filters/new">+ Add filter</a>`)
	if r := post(t, h, path+"/filters/choices", url.Values{"filter_" + shorts: {"off"}}); r.location != path+"/settings?msg=Saved+the+filters+for+NFL.#filters" {
		t.Errorf("saving the feed's choices: %s", r.location)
	}
	if c, _ := st.FeedChoices(ctx, f.ID); len(c) != 1 || c[shortsID] {
		t.Errorf("feed choices: %v", c)
	}
	contains("feed settings", get(t, h, path+"/settings").body, `name="filter_`+shorts+`" value="off" checked`)
	// Saving the feed's form keeps choices it didn't post.
	postFile(t, h, path, url.Values{"name": {"NFL"}, "frequency": {"daily"}}, "")
	if c, _ := st.FeedChoices(ctx, f.ID); len(c) != 1 || c[shortsID] {
		t.Errorf("feed choices after saving the feed: %v", c)
	}

	// The NFL channel turns Shorts back on, and adds a filter for one series.
	contains("source page", get(t, h, nflPath).body, "No filters apply here.", `href="`+nflPath+`/filters">Manage filters</a>`)
	contains("source's filters", get(t, h, nflPath+"/filters").body, "Default (off)", "off by default, from NFL")
	post(t, h, nflPath+"/filters/choices", url.Values{"filter_" + shorts: {"on"}})
	// The page for a new filter is the same from every list, except that
	// from a feed's or source's it can be turned on there too.
	newPage := get(t, h, nflPath+"/filters/new").body
	contains("source's new filter page", newPage, `back to <a href="`+nflPath+`/filters">Filters for NFL channel</a>`,
		`name="enabled" value="on" > On by default, everywhere`, `name="here" value="on" checked> Also turn on for NFL channel`)
	if global := get(t, h, "/settings/filters/new").body; strings.Contains(global, `name="here"`) || !strings.Contains(global, `name="enabled" value="on" > On by default`) {
		t.Error("a new filter from the Filters page starts off, with nowhere else to turn it on")
	}
	r := post(t, h, nflPath+"/filters", url.Values{"name": {"Top 100 only"}, "action": {"only"}, "field": {"title"},
		"match": {"contains"}, "pattern": {"NFL Top 100"}, "here": {"on"}})
	if message(r) != "Added the Top 100 only filter." || !strings.HasPrefix(r.location, nflPath+"/filters?") {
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
	contains("Filters page", get(t, h, "/settings/filters").body, `Top 100 only <span class="meta">· off by default · on for 1 source</span>`)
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

	// Only the NFL channel's Top 100 videos, with no Shorts, make the edition.
	now := time.Now()
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "1", Title: "NFL Top 100: #1", Link: "https://www.youtube.com/watch?v=a", PublishedAt: now},
		{GUID: "2", Title: "NFL Top 100: #2", Link: "https://www.youtube.com/shorts/b", PublishedAt: now},
		{GUID: "3", Title: "Game highlights", Link: "https://www.youtube.com/watch?v=c", PublishedAt: now},
	})
	st.UpsertItems(ctx, srcs[1].ID, []store.NewItem{{GUID: "1", Title: "A short", Link: "https://www.youtube.com/shorts/d", PublishedAt: now}})
	if r := post(t, h, path+"/preview", nil); !strings.Contains(r.body, "NFL Top 100: #1") || strings.Contains(r.body, "#2") ||
		strings.Contains(r.body, "Game highlights") || !strings.Contains(r.body, "A short") || !strings.Contains(r.body, "2 hidden by filters") {
		t.Errorf("preview: %s", r.body)
	}

	// Saving it from another source's list changes the filter, not that
	// source's choices, and goes back to that list.
	topForm := url.Values{"name": {"Top 100 only"}, "action": {"only"}, "field": {"title"}, "match": {"contains"},
		"pattern": {"NFL Top 100"}, "here": {"on"}}
	if r := post(t, h, otherPath+"/filters/"+top, topForm); message(r) != "Saved the Top 100 only filter." ||
		!strings.HasPrefix(r.location, otherPath+"/filters?") {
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
	contains("Filters page", get(t, h, "/settings/filters").body, `Hides stories whose summary matches the pattern &#34;\bsponsor(ed)?\b&#34;`)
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
	from, _ := st.CreateFeed(ctx, "From", "0 6 * * *", "Europe/Paris")
	to, _ := st.CreateFeed(ctx, "To", "", "UTC")
	news, _ := st.CreateSection(ctx, from.ID, 0, "News")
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

	if r := post(t, h, path+"/sources/transfer", url.Values{"to": {itoa(to.ID)}, "action": {"move"}}); !strings.Contains(r.location, "err=Tick+the+sources+to+move+first.") {
		t.Errorf("nothing ticked: %q", r.location)
	}
	r = post(t, h, path+"/sources/transfer", url.Values{"to": {itoa(to.ID)}, "action": {"copy"},
		"source": {itoa(srcs[0].ID), itoa(srcs[1].ID)}})
	if want := "Copied 1 source to To. To already has this one: B."; message(r) != want || !strings.HasPrefix(r.location, path+"?") {
		t.Errorf("copy: %q at %q, want %q", message(r), r.location, want)
	}
	if got, _ := st.ListSources(ctx, to.ID); len(got) != 2 || got[1].SectionName() != "News" {
		t.Errorf("after copy: %+v", got)
	}

	// Moving everything to a new feed, set up like this one, goes there.
	r = post(t, h, path+"/sources/transfer", url.Values{"to": {"new"}, "name": {"Copy"}, "action": {"move"},
		"all": {"1"}, "back": {"settings"}})
	dup, err := st.GetFeed(ctx, "Copy")
	if err != nil || dup.Schedule != "0 6 * * *" || dup.Timezone != "Europe/Paris" {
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
}

func TestReplacedEditions(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	f, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *", "UTC")
	dir := t.TempDir()
	run := time.Date(2026, 10, 22, 6, 0, 0, 0, time.UTC)
	edition := func(name string, end time.Time) int64 {
		path := filepath.Join(dir, name+".html")
		os.WriteFile(path, []byte("<!doctype html><body class=x><h1>"+name+"</h1></body>"), 0o644)
		id, err := st.AddEdition(ctx, store.Edition{Series: f.ID, FeedName: f.Name, Timezone: f.Timezone, Destination: path,
			ItemCount: 1, Period: store.Period{Start: run.Add(-24 * time.Hour), End: end}, BlockEnd: run})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	early := edition("early", run.Add(-time.Hour))
	if r := get(t, h, "/editions/"+itoa(early)); !strings.Contains(r.body, "Preview, with the") ||
		!strings.Contains(r.body, "<body class=x><nav") {
		t.Errorf("early edition: %s", r.body)
	}
	if r := get(t, h, "/?series="+itoa(f.ID)); !strings.Contains(r.body, "· preview") {
		t.Errorf("archive should mark the early edition: %s", r.body)
	}
	full := edition("full", run)
	r := get(t, h, "/?series="+itoa(f.ID))
	if strings.Contains(r.body, "/editions/"+itoa(early)+`"`) || !strings.Contains(r.body, "/editions/"+itoa(full)+`"`) {
		t.Errorf("archive should list only the complete edition: %s", r.body)
	}
	if r := get(t, h, "/editions/"+itoa(early)); !strings.Contains(r.body, "An earlier version") ||
		!strings.Contains(r.body, `href="/editions/`+itoa(full)+`"`) {
		t.Errorf("replaced edition should point to its replacement: %s", r.body)
	}
	for _, p := range []string{"/?series=abc", "/?series=0"} {
		if r := get(t, h, p); r.code != 404 {
			t.Errorf("%s: code=%d, want 404", p, r.code)
		}
	}
}

func TestTimeline(t *testing.T) {
	ctx := context.Background()
	s, st, db := newServerAt(t, filepath.Join(t.TempDir(), "test.db"))
	h := s.Handler()
	now := time.Now()
	f, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *", "UTC")
	db.Exec(`UPDATE feeds SET created_at = ? WHERE id = ?`, now.Add(-10*24*time.Hour).Unix(), f.ID)
	f, _ = st.GetFeedByID(ctx, f.ID)
	st.AddSource(ctx, f.ID, store.SourceFields{URL: "http://127.0.0.1:1/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, f.ID)
	path := "/feeds/" + itoa(f.ID)

	// The latest block that has ended, and the ones before it: a story in
	// the latest, one in the one before (which has an edition), none in the
	// next, and one in the one before that.
	day := 24 * time.Hour
	last := digest.LastRun(f, now)
	end := func(back int) time.Time { return last.Add(-time.Duration(back) * day) }
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{
		{GUID: "0", Title: "latest", Link: "https://example.com/0", PublishedAt: end(0).Add(-2 * time.Hour)},
		{GUID: "1", Title: "yesterday", Link: "https://example.com/1", PublishedAt: end(1).Add(-2 * time.Hour)},
		{GUID: "3", Title: "older", Link: "https://example.com/3", PublishedAt: end(3).Add(-2 * time.Hour)},
	})
	file := filepath.Join(t.TempDir(), "made.html")
	os.WriteFile(file, []byte("<body><h1>made</h1></body>"), 0o644)
	made, _ := st.AddEdition(ctx, store.Edition{Series: f.ID, FeedName: f.Name, Timezone: f.Timezone, Destination: file,
		ItemCount: 1, Period: digest.Block(f, end(1)), BlockEnd: end(1)})
	block := func(back int) string { return path + "/blocks/" + strconv.FormatInt(end(back).Unix(), 10) }

	r := get(t, h, "/?series="+itoa(f.ID))
	for _, want := range []string{
		`href="` + block(0) + `"`, "not made yet · 1 story",
		`href="/editions/` + itoa(made) + `"`,
		"no stories",
		`href="` + block(3) + `"`,
		"Daily at 06:00",
	} {
		if !strings.Contains(r.body, want) {
			t.Errorf("timeline should have %q", want)
		}
	}
	if strings.Contains(r.body, `href="`+block(1)+`"`) || strings.Contains(r.body, `href="`+block(2)+`"`) {
		t.Error("blocks with an edition, or without stories, shouldn't be built from the timeline")
	}
	// Ten days of blocks fit on a page; forty don't.
	if strings.Contains(r.body, "before=") {
		t.Error("ten days shouldn't need another page")
	}
	db.Exec(`UPDATE feeds SET created_at = ? WHERE id = ?`, now.Add(-40*day).Unix(), f.ID)
	r = get(t, h, "/?series="+itoa(f.ID))
	if !strings.Contains(r.body, "&amp;before=") {
		t.Error("forty days should page")
	}
	db.Exec(`UPDATE feeds SET created_at = ? WHERE id = ?`, now.Add(-10*day).Unix(), f.ID)

	// Stepping from the edition skips the block without stories.
	r = get(t, h, "/editions/"+itoa(made))
	if !strings.Contains(r.body, `href="`+block(3)+`" rel="prev"`) || !strings.Contains(r.body, `href="`+block(0)+`" rel="next"`) ||
		!strings.Contains(r.body, "(not made yet)") {
		t.Errorf("edition steps: %s", r.body)
	}

	// Opening a block builds its edition, once.
	r = get(t, h, block(3))
	built := strings.TrimPrefix(r.location, "/editions/")
	if r.code != http.StatusSeeOther || built == r.location {
		t.Fatalf("build: code=%d location=%q", r.code, r.location)
	}
	if again := get(t, h, block(3)); again.location != r.location {
		t.Errorf("opening it again should find it: %q", again.location)
	}
	id, _ := strconv.ParseInt(built, 10, 64)
	e, _ := st.GetEdition(ctx, id)
	if !e.BlockEnd.Equal(end(3)) || e.ItemCount != 1 || !e.Late() {
		t.Errorf("built edition = %+v", e)
	}
	if r := get(t, h, r.location); !strings.Contains(r.body, "its block ended") {
		t.Errorf("a late edition should say so: %s", r.body)
	}
	if r := get(t, h, "/?series="+itoa(f.ID)); !strings.Contains(r.body, "· made later") {
		t.Error("the timeline should mark it made later")
	}
	if r := get(t, h, block(2)); !strings.Contains(message(r), "has no stories") {
		t.Errorf("empty block: %q", r.location)
	}
	// Nothing has come in for the next edition yet.
	if r := post(t, h, path+"/publish", nil); !strings.HasPrefix(message(r), "No stories yet for the ") {
		t.Errorf("publishing nothing: %q", message(r))
	}
	next := digest.BlockOf(f, now.Add(time.Hour))
	for _, p := range []string{path + "/blocks/123", path + "/blocks/" + strconv.FormatInt(next.Unix(), 10), path + "/blocks/x"} {
		if r := get(t, h, p); r.code != 404 {
			t.Errorf("%s: code=%d, want 404", p, r.code)
		}
	}
}
