package discover

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const rss = `<?xml version="1.0"?><rss version="2.0"><channel><title>%s</title></channel></rss>`

// serve serves pages by path; anything else is a 404.
func serve(t *testing.T, pages map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, ok := pages[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(page))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func find(t *testing.T, srv *httptest.Server, path string) []Feed {
	t.Helper()
	f := &Finder{Client: srv.Client(), UserAgent: "test"}
	feeds, err := f.Find(context.Background(), srv.URL+path)
	if err != nil {
		t.Fatal(err)
	}
	return feeds
}

func TestFeedItself(t *testing.T) {
	srv := serve(t, map[string]string{"/news.xml": fmt.Sprintf(rss, "News")})
	got := find(t, srv, "/news.xml")
	if want := []Feed{{URL: srv.URL + "/news.xml", Title: "News"}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestAnnouncedFeeds(t *testing.T) {
	srv := serve(t, map[string]string{
		"/": `<html><head>
			<link rel="alternate" type="application/rss+xml" title="Top stories" href="/top.xml">
			<link rel="alternate" type="application/atom+xml" title="World" href="world.atom">
			<link rel="alternate" type="application/rss+xml" title="Gone" href="/gone.xml">
			<link rel="alternate" type="application/rss+xml" href="/top.xml">
			<link rel="stylesheet" type="text/css" href="/style.css">
			</head><body></body></html>`,
		"/top.xml":    fmt.Sprintf(rss, "Example: Top"),
		"/world.atom": `<feed xmlns="http://www.w3.org/2005/Atom"><title></title></feed>`,
	})
	got := find(t, srv, "/")
	want := []Feed{{URL: srv.URL + "/top.xml", Title: "Example: Top"}, {URL: srv.URL + "/world.atom", Title: "World"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCommonPath(t *testing.T) {
	srv := serve(t, map[string]string{
		"/blog/post": `<html><head><title>A post</title></head></html>`,
		"/rss.xml":   fmt.Sprintf(rss, "Blog"),
		"/atom.xml":  fmt.Sprintf(rss, "Blog again"),
	})
	got := find(t, srv, "/blog/post")
	if want := []Feed{{URL: srv.URL + "/rss.xml", Title: "Blog"}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNoFeed(t *testing.T) {
	srv := serve(t, map[string]string{"/": `<html></html>`})
	f := &Finder{Client: srv.Client()}
	if feeds, err := f.Find(context.Background(), srv.URL+"/"); err == nil {
		t.Errorf("found %v, want an error", feeds)
	}
}

func TestRewrite(t *testing.T) {
	for link, want := range map[string]string{
		"https://www.youtube.com/channel/UCabc":         "https://www.youtube.com/feeds/videos.xml?channel_id=UCabc",
		"https://m.youtube.com/channel/UCabc/videos":    "https://www.youtube.com/feeds/videos.xml?channel_id=UCabc",
		"https://www.youtube.com/playlist?list=PLxyz":   "https://www.youtube.com/feeds/videos.xml?playlist_id=PLxyz",
		"https://www.youtube.com/@someone":              "",
		"https://old.reddit.com/r/golang/":              "https://www.reddit.com/r/golang/.rss",
		"https://www.reddit.com/user/someone/submitted": "https://www.reddit.com/user/someone/.rss",
		"https://reddit.com/":                           "",
		"https://github.com/golang/go":                  "https://github.com/golang/go/releases.atom",
		"https://github.com/golang":                     "",
		"https://example.com/channel/UCabc":             "",
	} {
		u, _ := url.Parse(link)
		var got string
		if feeds := rewrite(u); len(feeds) > 0 {
			got = feeds[0].URL
		}
		if got != want {
			t.Errorf("rewrite(%s) = %q, want %q", link, got, want)
		}
	}
}

func TestListedFeedsThatFail(t *testing.T) {
	srv := serve(t, map[string]string{
		"/": `<link rel="alternate" type="application/rss+xml" title="Videos" href="/down.xml">`,
	})
	got := find(t, srv, "/")
	if want := []Feed{{URL: srv.URL + "/down.xml", Title: "Videos"}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPageListingManyFeeds(t *testing.T) {
	var asked, now, most atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			for i := range 400 {
				fmt.Fprintf(w, `<link rel="alternate" type="application/rss+xml" href="/%d.xml">`, i)
			}
			return
		}
		asked.Add(1)
		n := now.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		now.Add(-1)
		fmt.Fprintf(w, rss, strings.TrimPrefix(r.URL.Path, "/"))
	}))
	defer srv.Close()
	if got := find(t, srv, "/"); len(got) != maxListed {
		t.Errorf("found %d feeds, want the first %d", len(got), maxListed)
	}
	if asked.Load() != maxListed || most.Load() > maxAtOnce {
		t.Errorf("fetched %d feeds, %d at once; want %d, at most %d at once", asked.Load(), most.Load(), maxListed, maxAtOnce)
	}
}
