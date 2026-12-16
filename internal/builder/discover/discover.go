// Package discover finds the feeds a link leads to, so a source can be added
// from a website, a YouTube channel or a feed's own address alike, including
// the feeds an RSSHub server makes for sites without good ones.
package discover

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/mmcdole/gofeed"
	"golang.org/x/net/html"

	"paperwait/internal/textutil"
)

const maxBody = 10 << 20

// maxListed is how many of the feeds a page lists are looked at, and
// maxAtOnce how many are fetched at a time, so a page listing thousands
// doesn't have Paperwait flood a site.
const (
	maxListed = 50
	maxAtOnce = 8
)

// commonPaths are where sites that don't announce their feed tend to keep it.
var commonPaths = []string{"/feed", "/rss", "/rss.xml", "/atom.xml", "/feed.xml", "/index.xml"}

// Feed is one feed a link leads to.
type Feed struct {
	URL   string
	Title string // the feed's own title, or the page's name for it
}

type Finder struct {
	Client    *http.Client
	UserAgent string
	RSSHub    string // the address of an RSSHub server to ask, if any
}

// Find returns the feeds link leads to, trying in turn:
//   - link itself, if it's a feed,
//   - the feeds RSSHub has for it, if there's an RSSHub server (see rsshub),
//   - the feed a known site keeps at a predictable address (see rewriters),
//   - the feeds its page announces in <link rel="alternate"> tags,
//   - the first of commonPaths on its site that is a feed.
//
// The feeds returned have been fetched and parsed, except a page's listed
// feeds when none of them load. Finding none is an error.
func (f *Finder) Find(ctx context.Context, link string) ([]Feed, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}
	body, final, getErr := f.get(ctx, link)
	if getErr == nil {
		if feed, err := gofeed.NewParser().Parse(bytes.NewReader(body)); err == nil {
			return []Feed{{URL: link, Title: textutil.StripHTML(feed.Title)}}, nil
		}
	}
	if feeds := f.verify(ctx, f.rsshub(ctx, u)); len(feeds) > 0 {
		return feeds, nil
	}
	if feeds := f.verify(ctx, rewrite(u)); len(feeds) > 0 {
		return feeds, nil
	}
	if getErr != nil {
		return nil, getErr
	}
	listed := announced(body, final)
	if feeds := f.verify(ctx, listed); len(feeds) > 0 {
		return feeds, nil
	}
	if len(listed) > 0 {
		// The page names its feeds but none loaded just now (YouTube's often
		// fail for a while): trust the page rather than find nothing.
		return listed, nil
	}
	for _, p := range commonPaths {
		guess := &url.URL{Scheme: final.Scheme, Host: final.Host, Path: p}
		if feeds := f.verify(ctx, []Feed{{URL: guess.String()}}); len(feeds) > 0 {
			return feeds, nil
		}
	}
	return nil, ErrNoFeed
}

// ErrNoFeed is Find's error when link loads but leads to no feed.
var ErrNoFeed = errors.New("no feed found")

// verify fetches candidates, maxAtOnce at a time, returning the ones that are
// feeds, in order, titled by the feed where it names itself.
func (f *Finder) verify(ctx context.Context, candidates []Feed) []Feed {
	ok := make([]bool, len(candidates))
	sem := make(chan struct{}, maxAtOnce)
	var wg sync.WaitGroup
	for i := range candidates {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			body, _, err := f.get(ctx, candidates[i].URL)
			if err != nil {
				return
			}
			feed, err := gofeed.NewParser().Parse(bytes.NewReader(body))
			if err != nil {
				return
			}
			if title := textutil.StripHTML(feed.Title); title != "" {
				candidates[i].Title = title
			}
			ok[i] = true
		}()
	}
	wg.Wait()
	var out []Feed
	for i, c := range candidates {
		if ok[i] {
			out = append(out, c)
		}
	}
	return out
}

// get downloads link, returning its body and the URL it ended up at after
// redirects.
func (f *Finder) get(ctx context.Context, link string) ([]byte, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", f.UserAgent)
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("%s: unexpected status %s", link, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return body, resp.Request.URL, err
}

// feedTypes are the <link type>s that announce a feed gofeed can read.
var feedTypes = map[string]bool{
	"application/rss+xml":   true,
	"application/atom+xml":  true,
	"application/feed+json": true,
}

// announced returns the first maxListed feeds a page lists in its
// <link rel="alternate"> tags, resolved against the page's address.
func announced(page []byte, base *url.URL) []Feed {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return nil
	}
	var out []Feed
	seen := map[string]bool{}
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.Data != "link" {
			continue
		}
		attr := map[string]string{}
		for _, a := range n.Attr {
			attr[a.Key] = strings.TrimSpace(a.Val)
		}
		if !hasWord(attr["rel"], "alternate") || !feedTypes[strings.ToLower(attr["type"])] {
			continue
		}
		ref, err := base.Parse(attr["href"])
		if err != nil || (ref.Scheme != "http" && ref.Scheme != "https") || seen[ref.String()] {
			continue
		}
		seen[ref.String()] = true
		out = append(out, Feed{URL: ref.String(), Title: attr["title"]})
		if len(out) == maxListed {
			break
		}
	}
	return out
}

func hasWord(list, word string) bool {
	for _, w := range strings.Fields(list) {
		if strings.EqualFold(w, word) {
			return true
		}
	}
	return false
}
