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
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>%s blog</title>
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
