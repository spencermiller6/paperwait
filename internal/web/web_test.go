package web

import (
	"bytes"
	"context"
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
	"strconv"
	"strings"
	"testing"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/fetch"
	"myfeed/internal/opml"
	"myfeed/internal/pipeline"
	"myfeed/internal/store"
)

func newServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := &pipeline.Pipeline{
		Store:     st,
		Fetcher:   fetch.New(),
		Deliverer: deliver.File{Dir: t.TempDir()},
		Log:       log,
	}
	return &Server{Store: st, Pipeline: p, Log: log}, st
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
	id, err := st.RecordDelivery(ctx, f.ID, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	goneID, err := st.RecordDelivery(ctx, f.ID, filepath.Join(t.TempDir(), "deleted.html"), nil)
	if err != nil {
		t.Fatal(err)
	}

	r := get(t, h, "/")
	if r.code != 200 || !strings.Contains(r.body, "/editions/"+itoa(id)) {
		t.Errorf("index: code=%d body=%q", r.code, r.body)
	}
	if !strings.Contains(r.body, "Morning &lt;Post&gt;") {
		t.Error("feed name should be HTML-escaped on the index")
	}

	if r := get(t, h, "/editions/"+itoa(id)); r.code != 200 || r.body != "<h1>the paper</h1>" {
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
	if r := get(t, h, "/feeds"); !strings.Contains(r.body, `href="`+path+`"`) || !strings.Contains(r.body, `href="`+path+`/edit"`) ||
		!strings.Contains(r.body, "Daily at 06:00 · next ") {
		t.Errorf("feeds page: %s", r.body)
	}
	if r := get(t, h, path); r.code != 200 || !strings.Contains(r.body, rss.URL+"/a.xml") || !strings.Contains(r.body, path+"/edit") {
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
	edit := get(t, h, path+"/edit").body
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
			t.Errorf("edit page should contain %q", want)
		}
	}
	if strings.Contains(edit, `name="weekday" value="2" checked`) {
		t.Error("Tuesday should not be checked")
	}
	postFile(t, h, path, url.Values{"name": {"Morning"}, "frequency": {"manual"}, "timezone": {"UTC"}}, "")
	if got, _ := st.GetFeedByID(ctx, f.ID); got.Name != "Morning" || got.Schedule != "" || got.Timezone != "UTC" {
		t.Errorf("manual not saved: %+v", got)
	}
	if r := get(t, h, "/feeds/999/edit"); r.code != 404 {
		t.Errorf("edit missing feed: %d", r.code)
	}

	// Sources.
	if r := post(t, h, path+"/sources", url.Values{"url": {"javascript:alert(1)"}}); !strings.Contains(message(r), "isn't a web address") {
		t.Errorf("bad url: %q", message(r))
	}
	if r := post(t, h, path+"/sources", url.Values{"url": {rss.URL + "/b.xml"}}); message(r) != "Source added (1 new items)." {
		t.Errorf("add source: %q", message(r))
	}
	if r := post(t, h, path+"/sources", url.Values{"url": {rss.URL + "/missing"}}); !strings.Contains(message(r), "fetching it failed") {
		t.Errorf("broken source: %q", message(r))
	}
	if r := get(t, h, path); !strings.Contains(r.body, "b blog") || !strings.Contains(r.body, "404 Not Found") {
		t.Error("feed page should show the fetched title and the failure")
	}
	post(t, h, path+"/sources/remove", url.Values{"url": {rss.URL + "/missing"}})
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
	if ds, _ := st.ListDeliveries(ctx, 10); len(ds) != 0 {
		t.Error("preview must not record a delivery")
	}
	r = post(t, h, path+"/publish", nil)
	ds, _ := st.ListDeliveries(ctx, 10)
	if len(ds) != 1 || r.location != "/editions/"+itoa(ds[0].ID) || ds[0].ItemCount != 2 {
		t.Fatalf("publish: %+v, deliveries %+v", r, ds)
	}
	if r := get(t, h, r.location); !strings.Contains(r.body, "a story") {
		t.Error("published edition should be viewable")
	}
	if r := post(t, h, path+"/publish", nil); message(r) != "Nothing new to publish." {
		t.Errorf("second publish: %q", message(r))
	}
	if r := post(t, h, path+"/preview", nil); message(r) != "Nothing new to preview." {
		t.Errorf("empty preview: %q", message(r))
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

func TestSourcesTable(t *testing.T) {
	ctx := context.Background()
	s, st := newServer(t)
	h := s.Handler()
	rss := rssServer(t)
	a, b, c := rss.URL+"/a.xml", rss.URL+"/b.xml", rss.URL+"/c.xml"

	// Build a feed from scratch, one row per source; blank rows are ignored.
	r := postFile(t, h, "/feeds", url.Values{
		"name": {"Built"}, "frequency": {"manual"},
		"src_key":   {"new-0", "new-js0", "new-js1"},
		"src_title": {"", "My B", ""},
		"src_url":   {a, b, ""},
		"src_site":  {"", "https://b.example/", ""},
	}, "")
	f, err := st.GetFeed(ctx, "Built")
	if err != nil {
		t.Fatalf("create: %v %+v", err, r)
	}
	path := "/feeds/" + itoa(f.ID)
	srcs, _ := st.ListSources(ctx, f.ID)
	if len(srcs) != 2 {
		t.Fatalf("want 2 sources, got %+v", srcs)
	}
	// New sources are fetched on save: A picks up its own title and website.
	if g := srcs[0]; g.DisplayName() != "a blog" || g.SectionID != 0 || g.SiteURL != "https://example.com/a/" || g.LastFetchedAt.IsZero() {
		t.Errorf("a: %+v", g)
	}
	if g := srcs[1]; g.DisplayName() != "My B" || g.FeedTitle != "b blog" || g.SiteURL != "https://b.example/" {
		t.Errorf("b: %+v", g)
	}

	// Put A in a nested section, from the feed page.
	post(t, h, path+"/sections", url.Values{"name": {"News"}})
	secs, _ := st.ListSections(ctx, f.ID)
	news := secs[0]
	post(t, h, path+"/sections", url.Values{"name": {"Local"}, "parent": {itoa(news.ID)}})
	local, _ := st.EnsureSection(ctx, f.ID, []string{"News", "Local"})
	r = postFile(t, h, path, url.Values{"name": {"Built"}, "frequency": {"manual"},
		"src_key": {itoa(srcs[0].ID), itoa(srcs[1].ID)}, "src_url": {a, b},
		"src_title": {"", "My B"}, "src_site": {"", "https://b.example/"}, "src_section": {itoa(local), ""}}, "")
	if message(r) != "Saved." {
		t.Fatalf("move into section: %q %q", message(r), formError(r))
	}

	// The edit page lists them as rows, ending with a blank one.
	page := get(t, h, path+"/edit").body
	for _, want := range []string{
		`name="src_url" value="` + a + `"`,
		`name="src_title" value="" aria-label="Name" placeholder="a blog"`,
		`name="src_title" value="My B"`,
		`<option value="` + itoa(local) + `" selected>News / Local</option>`,
		`<option value="` + itoa(news.ID) + `" >News</option>`,
		`name="src_key" value="new-0"`,
		`Sources (2)`,
		`href="` + path + `/opml"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("edit page should contain %q", want)
		}
	}

	ka, kb := itoa(srcs[0].ID), itoa(srcs[1].ID)
	base := url.Values{"name": {"Built"}, "frequency": {"manual"}}
	withRows := func(rows url.Values) url.Values {
		v := url.Values{}
		for k, vs := range base {
			v[k] = vs
		}
		for k, vs := range rows {
			v[k] = vs
		}
		return v
	}

	// Problems re-show the table as typed and change nothing.
	for _, tt := range []struct {
		rows url.Values
		want string
	}{
		{url.Values{"src_key": {ka, kb}, "src_url": {a, a}, "src_title": {"", ""}}, "Row 2: " + a + " is already listed in row 1."},
		{url.Values{"src_key": {ka, "new-0"}, "src_url": {a, "not a url"}}, `Row 2: "not a url" isn't a web address`},
		{url.Values{"src_key": {ka, "new-0"}, "src_url": {a, ""}, "src_title": {"", "Orphan"}}, "Row 2: a source needs a feed URL."},
		{url.Values{"src_key": {ka}, "src_url": {a}, "src_section": {"999"}}, "Row 1: its section no longer exists."},
		{url.Values{"src_key": {ka}, "src_url": {a}, "src_site": {"ftp://x"}}, "Row 1: the website"},
	} {
		r := postFile(t, h, path, withRows(tt.rows), "")
		if r.code != http.StatusUnprocessableEntity || !strings.Contains(formError(r), tt.want) {
			t.Errorf("%v: code=%d error=%q, want %q", tt.rows, r.code, formError(r), tt.want)
		}
		if !strings.Contains(r.body, `class="srow problem"`) {
			t.Errorf("%v: the bad row should be highlighted", tt.rows)
		}
	}
	if got, _ := st.ListSources(ctx, f.ID); len(got) != 2 || got[1].Title != "My B" || got[0].SectionID != local {
		t.Errorf("rejected saves changed sources: %+v", got)
	}

	// Rename A, move B's URL to C, remove nothing yet, and add B back as a new row.
	r = postFile(t, h, path, withRows(url.Values{
		"src_key":     {ka, kb, "new-js0"},
		"src_title":   {"Alpha", "Was B", ""},
		"src_url":     {a, c, b},
		"src_site":    {"https://example.com/a/", "", ""},
		"src_section": {"", itoa(news.ID), itoa(news.ID)},
	}), "")
	if message(r) != "Saved." {
		t.Errorf("edit: %q", message(r))
	}
	got, _ := st.ListSources(ctx, f.ID)
	if len(got) != 3 || got[0].DisplayName() != "Alpha" || got[0].SectionID != 0 ||
		got[1].URL != c || got[1].FeedTitle != "c blog" || got[1].SiteURL != "https://example.com/c/" ||
		got[2].URL != b {
		t.Errorf("after edit: %+v", got)
	}

	// Remove one; a key from another feed is ignored.
	otherFeed, _ := st.CreateFeed(ctx, "Other", "", "UTC")
	st.AddSource(ctx, otherFeed.ID, store.SourceFields{URL: "http://other/feed"})
	otherSrc, _ := st.ListSources(ctx, otherFeed.ID)
	kc := itoa(got[1].ID)
	postFile(t, h, path, withRows(url.Values{
		"src_key": {ka, kc, itoa(otherSrc[0].ID)}, "src_url": {a, c, "http://hijack/"},
		"src_title": {"Alpha", "Was B", ""}, "src_site": {"https://example.com/a/", "", ""}, "src_remove": {kc},
		"src_section": {"", itoa(news.ID), ""},
	}), "")
	if got, _ := st.ListSources(ctx, f.ID); len(got) != 2 || got[0].URL != a || got[1].URL != b || got[1].SectionName() != "News" {
		t.Errorf("after remove: %+v", got)
	}
	if o, _ := st.ListSources(ctx, otherFeed.ID); o[0].URL != "http://other/feed" {
		t.Errorf("another feed's source was changed: %+v", o)
	}

	// A broken new URL is saved but reported.
	r = postFile(t, h, path, withRows(url.Values{"src_key": {"new-0"}, "src_url": {rss.URL + "/missing"}}), "")
	if !strings.Contains(message(r), "1 new or changed source couldn't be fetched") {
		t.Errorf("broken source: %q", message(r))
	}

	// Download as OPML.
	r = get(t, h, path+"/opml")
	if r.code != 200 || !strings.Contains(r.body, `<opml version="2.0" xmlns:myfeed=`) {
		t.Fatalf("opml: code=%d", r.code)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path+"/opml", nil))
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="built.opml"` {
		t.Errorf("Content-Disposition = %q", cd)
	}
	doc, err := opml.Parse(strings.NewReader(r.body))
	tree := doc.Body
	if err != nil || tree.Count() != 3 || tree.Subs[0] != (opml.Subscription{Title: "Alpha", URL: a, SiteURL: "https://example.com/a/"}) ||
		tree.Folders[0].Title != "News" || len(tree.Folders[0].Subs) != 1 || tree.Folders[0].Folders[0].Title != "Local" {
		t.Errorf("opml round trip: %+v, %v", tree, err)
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
	for _, want := range []string{`data-move="` + path + `/sources/move"`, `<ul class="rows" data-section="0"><li class="row" data-source="` + a + `">`,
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
	postFile(t, h, "/feeds", url.Values{"name": {"F"}, "frequency": {"manual"}, "max_per_source": {"4"},
		"src_key": {"new-0", "new-1"}, "src_url": {"http://127.0.0.1:1/a", "http://127.0.0.1:1/b"}, "src_max": {"2", ""}}, "")
	f, err := st.GetFeed(ctx, "F")
	if err != nil || f.MaxPerSource != 4 {
		t.Fatalf("feed: %+v %v", f, err)
	}
	srcs, _ := st.ListSources(ctx, f.ID)
	if srcs[0].MaxPerSource != 2 || srcs[1].MaxPerSource != 0 {
		t.Errorf("sources: %+v", srcs)
	}
	path := "/feeds/" + itoa(f.ID)

	edit := get(t, h, path+"/edit").body
	for _, want := range []string{`name="max_per_source" value="4"`, `name="src_max" value="2"`,
		`name="src_max" value="" min="1" max="100" aria-label="Stories per edition"`, `placeholder="4"`} {
		if !strings.Contains(edit, want) {
			t.Errorf("edit page should contain %q", want)
		}
	}
	feedPage := get(t, h, path).body
	for _, want := range []string{"up to 4 stories per source", "up to 2 per edition"} {
		if !strings.Contains(feedPage, want) {
			t.Errorf("feed page should contain %q", want)
		}
	}

	// Bad values are reported; clearing the feed's goes back to the global one.
	keys := url.Values{"name": {"F"}, "frequency": {"manual"}, "src_key": {itoa(srcs[0].ID), itoa(srcs[1].ID)},
		"src_url": {srcs[0].URL, srcs[1].URL}}
	withMax := func(feed string, rows ...string) url.Values {
		v := url.Values{"max_per_source": {feed}, "src_max": rows}
		for k, vs := range keys {
			v[k] = vs
		}
		return v
	}
	if r := postFile(t, h, path, withMax("0", "", ""), ""); !strings.Contains(formError(r), "Stories per source should be") {
		t.Errorf("bad feed value: %q", formError(r))
	}
	if r := postFile(t, h, path, withMax("", "2", "abc"), ""); !strings.Contains(formError(r), "Row 2: stories per source should be") {
		t.Errorf("bad row value: %q", formError(r))
	}
	postFile(t, h, path, withMax("", "", ""), "")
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
	// Import, then Apply, then Export, in that order.
	if !strings.Contains(settingsPage, `data-picker="Import">
      <button data-apply data-busy="Applying…">Apply</button>
      <a class="button secondary" href="/settings/export">Export</a>`) {
		t.Error("settings page should offer Import, Apply and Export together")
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
	if page := get(t, h, feedPath+"/edit").body; !strings.Contains(page, `<label for="opml">OPML file (optional)</label>`) ||
		!strings.Contains(page, `data-picker="Import"
             data-chosen="{file} will be imported when you save.">
      <a class="button secondary" href="`+feedPath+`/opml">Export</a>`) {
		t.Error("edit page should offer Import and Export for OPML")
	}
	if page := get(t, h, "/feeds/new").body; !strings.Contains(page, `will be imported when you create the feed.`) {
		t.Error("a new feed's OPML import happens when it's created")
	}
	if n := strings.Count(settingsPage, `<button data-apply data-busy="Applying…">Apply</button>`); n != 5 {
		t.Errorf("settings page has %d Apply buttons, want 5 (theme, theme file, CSS, editions, configuration)", n)
	}
	// No picker uses its old wording.
	for _, path := range []string{"/settings", feedPath + "/edit", "/feeds/new"} {
		page := get(t, h, path).body
		for _, old := range []string{"Choose file…", "Load file…", "Import theme…", "Import…", "Save CSS", "Save theme", "Save settings", "data-submit"} {
			if strings.Contains(page, old) {
				t.Errorf("%s still says %q", path, old)
			}
		}
	}
	for _, path := range []string{"/settings", feedPath, feedPath + "/edit", "/feeds/new"} {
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
