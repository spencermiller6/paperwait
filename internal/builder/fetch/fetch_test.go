package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mmcdole/gofeed"

	"paperwait/internal/store"
)

// A trimmed-down YouTube channel feed: the description is only in media:group.
const youtubeFeed = `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns:yt="http://www.youtube.com/xml/schemas/2015" xmlns:media="http://search.yahoo.com/mrss/" xmlns="http://www.w3.org/2005/Atom">
 <title>Channel</title>
 <entry>
  <id>yt:video:abc</id>
  <title>A video</title>
  <link rel="alternate" href="https://www.youtube.com/watch?v=abc"/>
  <author><name>Channel</name></author>
  <published>2026-10-19T12:00:00+00:00</published>
  <media:group>
   <media:title>A video</media:title>
   <media:description>Today's video is sponsored by &lt;b&gt;Someone&lt;/b&gt;.</media:description>
  </media:group>
 </entry>
 <entry>
  <id>yt:video:def</id>
  <title>A short</title>
  <link rel="alternate" href="https://www.youtube.com/shorts/def"/>
  <published>2026-10-19T11:00:00+00:00</published>
  <summary>Its own summary wins.</summary>
  <media:group><media:description>Not this.</media:description></media:group>
 </entry>
</feed>`

func TestYouTubeDescriptions(t *testing.T) {
	feed, err := gofeed.NewParser().ParseString(youtubeFeed)
	if err != nil {
		t.Fatal(err)
	}
	video := toNewItem(feed.Items[0], time.Now())
	if video.Summary != "Today's video is sponsored by Someone." || video.Author != "Channel" ||
		video.Link != "https://www.youtube.com/watch?v=abc" {
		t.Errorf("video: %+v", video)
	}
	if short := toNewItem(feed.Items[1], time.Now()); !strings.HasPrefix(short.Summary, "Its own summary wins") {
		t.Errorf("short: %+v", short)
	}
}

// A story the feed gives no date is dated when it's fetched, and marked so.
func TestUndated(t *testing.T) {
	feed, err := gofeed.NewParser().ParseString(`<?xml version="1.0"?><rss version="2.0"><channel><title>T</title>
		<item><guid>1</guid><title>dated</title><pubDate>Mon, 19 Oct 2026 12:00:00 +0000</pubDate></item>
		<item><guid>2</guid><title>undated</title></item></channel></rss>`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if dated := toNewItem(feed.Items[0], now); dated.Undated || dated.PublishedAt.Equal(now) {
		t.Errorf("dated: %+v", dated)
	}
	if undated := toNewItem(feed.Items[1], now); !undated.Undated || !undated.PublishedAt.Equal(now) {
		t.Errorf("undated: %+v", undated)
	}
}

func TestFeedAuthor(t *testing.T) {
	for _, tt := range []struct{ name, feed, want string }{
		{"atom", `<feed xmlns="http://www.w3.org/2005/Atom"><title>Videos</title>
			<author><name>How Money Works</name></author></feed>`, "How Money Works"},
		{"rss", `<rss version="2.0"><channel><title>Blog</title>
			<managingEditor>jo@example.com (Jo Bloggs)</managingEditor></channel></rss>`, "Jo Bloggs"},
		{"podcast", `<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"><channel>
			<title>Show</title><itunes:author>A &lt;b&gt;Host&lt;/b&gt;</itunes:author></channel></rss>`, "A Host"},
		{"none", `<rss version="2.0"><channel><title>Blog</title></channel></rss>`, ""},
	} {
		feed, err := gofeed.NewParser().ParseString(tt.feed)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got := feedAuthor(feed); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

// feedServer serves a feed at /feed, and redirects or refuses as its routes say.
func feedServer(routes map[string]func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/feed", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<rss version="2.0"><channel><title>Wire</title><item><guid>1</guid><title>news</title></item></channel></rss>`)
	})
	for path, h := range routes {
		mux.HandleFunc(path, h)
	}
	return httptest.NewServer(mux)
}

func redirect(to string, code int) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, code) }
}

// fetchURL fetches u, which may redirect to the servers at others.
func fetchURL(u string, others ...string) Result {
	return New(append(others, u)...).fetchOne(context.Background(), store.Source{URL: u})
}

func TestErrorsLeaveOutTheURL(t *testing.T) {
	res := fetchURL("http://127.0.0.1:1/feed?key=secret")
	if res.Err == nil || strings.Contains(res.Err.Error(), "secret") {
		t.Errorf("err = %v, want one without the URL", res.Err)
	}
}

func TestMovedAndGone(t *testing.T) {
	other := feedServer(nil)
	defer other.Close()
	srv := feedServer(map[string]func(http.ResponseWriter, *http.Request){
		"/permanent":  redirect("/permanent2", http.StatusMovedPermanently),
		"/permanent2": redirect("/feed", http.StatusPermanentRedirect),
		"/temporary":  redirect("/temporary2", http.StatusMovedPermanently),
		"/temporary2": redirect("/feed", http.StatusFound),
		"/elsewhere":  redirect(other.URL+"/feed", http.StatusMovedPermanently),
		"/gone":       func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) },
	})
	defer srv.Close()
	withLogin := strings.Replace(srv.URL, "http://", "http://jo:pw@", 1)

	for _, tt := range []struct{ from, want string }{
		{srv.URL + "/feed", ""},
		{srv.URL + "/permanent", srv.URL + "/feed"},
		{srv.URL + "/temporary", ""},
		{srv.URL + "/elsewhere", other.URL + "/feed"},
		// A login moves with it on the same host, but would be lost on another.
		{withLogin + "/permanent", withLogin + "/feed"},
		{withLogin + "/elsewhere", ""},
	} {
		res := fetchURL(tt.from, other.URL)
		if res.Err != nil || res.MovedTo != tt.want {
			t.Errorf("%s: moved to %q (err %v), want %q", tt.from, res.MovedTo, res.Err, tt.want)
		}
	}
	if res := fetchURL(srv.URL + "/gone"); !errors.Is(res.Err, ErrGone) {
		t.Errorf("gone: err = %v, want ErrGone", res.Err)
	}
}
