package discover

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
)

func TestMatchPath(t *testing.T) {
	for _, tt := range []struct {
		source, path string
		want         map[string]string // nil for no match
	}{
		{"/:username/videos", "/@CGPGrey/videos", map[string]string{"username": "@CGPGrey"}},
		{"/:username/videos", "/@CGPGrey/videos/", map[string]string{"username": "@CGPGrey"}},
		{"/:username/videos", "/@CGPGrey", nil},
		{"/:username", "/@CGPGrey/videos", nil},
		{"/channel/:id", "/Channel/UC2C_jShtL725hvbm1arSV9w", map[string]string{"id": "UC2C_jShtL725hvbm1arSV9w"}},
		{"/r/:sub/:sort?", "/r/golang", map[string]string{"sub": "golang"}},
		{"/r/:sub/:sort?", "/r/golang/top", map[string]string{"sub": "golang", "sort": "top"}},
		{"/:owner/:repo/*", "/golang/go/releases/latest", map[string]string{"owner": "golang", "repo": "go"}},
		{"/u/:name", "/u/a%20b", map[string]string{"name": "a b"}},
		{"/search?q=:q", "/search", nil},
		{"/item/:id{\\d+}", "/item/1", nil},
		{"/", "/", map[string]string{}},
	} {
		got, ok := matchPath(tt.source, tt.path)
		if ok != (tt.want != nil) || (ok && !maps.Equal(got, tt.want)) {
			t.Errorf("%s on %s: got %v, %v", tt.source, tt.path, got, ok)
		}
	}
}

func TestFillTarget(t *testing.T) {
	for _, tt := range []struct {
		target string
		params map[string]string
		want   string // empty for none
	}{
		{"/youtube/user/:username/:routeParams?", map[string]string{"username": "@CGPGrey"}, "/youtube/user/@CGPGrey"},
		{"/reddit/subreddit/:sub/:sort?", map[string]string{"sub": "golang", "sort": "top"}, "/reddit/subreddit/golang/top"},
		{"/u/:name", map[string]string{"name": "a b/c"}, "/u/a%20b%2Fc"},
		{"/youtube/channel/:id", map[string]string{"username": "x"}, ""},
	} {
		got, ok := fillTarget(tt.target, tt.params)
		if ok != (tt.want != "") || got != tt.want {
			t.Errorf("%s: got %q, %v", tt.target, got, ok)
		}
	}
}

// toServer sends every request to srv, whatever its host, as a site would be reached.
type toServer struct{ srv *httptest.Server }

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := url.Parse(s.srv.URL)
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host = u.Scheme, u.Host
	resp, err := http.DefaultTransport.RoundTrip(out)
	if err == nil {
		resp.Request = r // as fetched from the site itself
	}
	return resp, err
}

func TestRSSHub(t *testing.T) {
	rules := `{"_name": "YouTube", "www": [
		{"title": "Channel with user handle", "docs": "https://docs.rsshub.app/routes/youtube",
		 "source": ["/user/:username", "/:username", "/:username/videos"], "target": "/youtube/user/:username"},
		{"title": "Channel with id", "source": ["/channel/:id", "/channel/:id/videos"], "target": "/youtube/channel/:id/:routeParams?"}]}`
	srv := serve(t, map[string]string{
		"/api/radar/rules/youtube.com":              rules,
		"/api/radar/rules/example.com":              "null",
		"/youtube/user/@CGPGrey":                    fmt.Sprintf(rss, "CGP Grey - YouTube"),
		"/youtube/channel/UC2C_jShtL725hvbm1arSV9w": fmt.Sprintf(rss, "CGP Grey - YouTube"),
		"/@CGPGrey":                             `<html><link rel="alternate" type="application/rss+xml" href="/own.xml"></html>`,
		"/own.xml":                              fmt.Sprintf(rss, "YouTube's own"),
		"/feeds/videos.xml?channel_id=UCbroken": fmt.Sprintf(rss, "YouTube's own"),
		"/blog/":                                `<html><link rel="alternate" type="application/rss+xml" href="/blog/feed.xml"></html>`,
		"/blog/feed.xml":                        fmt.Sprintf(rss, "Blog"),
	})
	const hub = "http://rsshub.local:1200"
	f := &Finder{Client: &http.Client{Transport: toServer{srv}}, UserAgent: "test", RSSHub: hub + "/"}
	find := func(link string) []Feed {
		t.Helper()
		feeds, err := f.Find(context.Background(), link)
		if err != nil {
			t.Fatalf("%s: %v", link, err)
		}
		return feeds
	}

	// RSSHub's feed comes before the site's own, with or without www.
	for _, link := range []string{"https://www.youtube.com/@CGPGrey", "https://youtube.com/@CGPGrey/videos"} {
		if got, want := find(link), []Feed{{URL: hub + "/youtube/user/@CGPGrey", Title: "CGP Grey - YouTube"}}; !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", link, got, want)
		}
	}
	if got := find("https://www.youtube.com/channel/UC2C_jShtL725hvbm1arSV9w"); len(got) != 1 ||
		got[0].URL != hub+"/youtube/channel/UC2C_jShtL725hvbm1arSV9w" {
		t.Errorf("channel: got %v", got)
	}
	// A feed RSSHub can't make just now, or a site it has no rules for, falls back to the usual.
	if got := find("https://www.youtube.com/channel/UCbroken"); len(got) != 1 ||
		got[0].URL != "https://www.youtube.com/feeds/videos.xml?channel_id=UCbroken" {
		t.Errorf("broken: got %v", got)
	}
	if got := find("https://example.com/blog/"); len(got) != 1 || got[0].URL != "https://example.com/blog/feed.xml" {
		t.Errorf("blog: got %v", got)
	}
	// Without RSSHub, nothing changes.
	f.RSSHub = ""
	if got := find("https://www.youtube.com/@CGPGrey"); len(got) != 1 || got[0].URL != "https://www.youtube.com/own.xml" {
		t.Errorf("without RSSHub: got %v", got)
	}
}
