// Package fetch downloads and parses RSS/Atom sources.
package fetch

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"

	"paperwait/internal/store"
	"paperwait/internal/textutil"
)

const (
	maxBody       = 10 << 20
	maxSummaryLen = 1000
)

type Fetcher struct {
	Client    *http.Client
	UserAgent string
	Workers   int
}

// New returns a Fetcher that connects only to public addresses, and to the
// servers at the URLs in trusted (empty ones are ignored), such as an RSSHub
// server on the same machine.
func New(trusted ...string) *Fetcher {
	return &Fetcher{
		Client:    &http.Client{Timeout: 30 * time.Second, Transport: transport(trusted)},
		UserAgent: "paperwait/0.1",
		Workers:   8,
	}
}

// Result is the outcome of fetching one source.
type Result struct {
	Source store.Source
	Title  string // the feed's own title, if it has one
	Author string // who the feed says makes it, if it says
	Link   string // the feed's website, if it says
	// MovedTo is where the source says it has moved for good, if it does
	// (see movedTo).
	MovedTo string
	Items   []store.NewItem
	Err     error
}

// ErrGone is a source's error when its site says it has taken the feed down
// for good.
var ErrGone = errors.New("gone: the site has taken this feed down (410 Gone); delete it, or find its new address")

// FetchAll fetches sources concurrently. Results are in the same order as sources.
func (f *Fetcher) FetchAll(ctx context.Context, sources []store.Source) []Result {
	results := make([]Result, len(sources))
	sem := make(chan struct{}, max(f.Workers, 1))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			results[i] = f.fetchOne(ctx, src)
		}()
	}
	wg.Wait()
	return results
}

func (f *Fetcher) fetchOne(ctx context.Context, src store.Source) Result {
	res := Result{Source: src}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		res.Err = err
		return res
	}
	req.Header.Set("User-Agent", f.UserAgent)
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml;q=0.9, */*;q=0.8")
	resp, err := f.Client.Do(req)
	if err != nil {
		res.Err = withoutURL(err)
		return res
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusGone:
		res.Err = ErrGone
		return res
	default:
		res.Err = fmt.Errorf("unexpected status %s", resp.Status)
		return res
	}
	parsed, err := gofeed.NewParser().Parse(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		res.Err = fmt.Errorf("parse: %w", err)
		return res
	}
	res.Title = textutil.StripHTML(parsed.Title)
	res.Author = feedAuthor(parsed)
	res.Link = safeLink(parsed.Link)
	res.MovedTo = movedTo(src.URL, resp)
	now := time.Now()
	for _, it := range parsed.Items {
		if it == nil {
			continue
		}
		res.Items = append(res.Items, toNewItem(it, now))
	}
	return res
}

// withoutURL drops the URL Go's client puts in its errors (`Get "<url>": …`):
// a source's URL can hold a secret, such as a subscriber's token, and its
// errors are logged.
func withoutURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}

// movedTo is where the source at from has moved for good: the address a
// fetch ended at, if every redirect on the way was permanent (301 or 308).
// It's "" if there were none, or any was temporary. A username and password
// in from carry over to the new address on the same host; if it's on another
// host, the source doesn't move, as they'd be lost.
func movedTo(from string, resp *http.Response) string {
	if resp.Request.Response == nil {
		return ""
	}
	for r := resp.Request; r.Response != nil; r = r.Response.Request {
		if c := r.Response.StatusCode; c != http.StatusMovedPermanently && c != http.StatusPermanentRedirect {
			return ""
		}
	}
	to := *resp.Request.URL
	if old, err := url.Parse(from); err == nil && old.User != nil {
		if old.Host != to.Host {
			return ""
		}
		to.User = old.User
	}
	return to.String()
}

// feedAuthor is the author a feed gives for itself, rather than for one
// story: Atom's author (a YouTube channel's name), RSS's managingEditor, or
// a podcast's itunes:author.
func feedAuthor(feed *gofeed.Feed) string {
	var name string
	switch {
	case feed.Author != nil:
		name = feed.Author.Name
	case len(feed.Authors) > 0 && feed.Authors[0] != nil:
		name = feed.Authors[0].Name
	}
	if name == "" && feed.ITunesExt != nil {
		name = feed.ITunesExt.Author
	}
	return textutil.StripHTML(name)
}

func toNewItem(it *gofeed.Item, now time.Time) store.NewItem {
	published, undated := now, false
	switch {
	case it.PublishedParsed != nil:
		published = *it.PublishedParsed
	case it.UpdatedParsed != nil:
		published = *it.UpdatedParsed
	default:
		undated = true
	}

	body := it.Description
	if body == "" {
		body = it.Content
	}
	if body == "" {
		body = mediaDescription(it)
	}

	author := ""
	if it.Author != nil {
		author = it.Author.Name
	} else if len(it.Authors) > 0 && it.Authors[0] != nil {
		author = it.Authors[0].Name
	}

	title := textutil.StripHTML(it.Title)
	if title == "" {
		title = "(untitled)"
	}

	return store.NewItem{
		GUID:        guid(it, title),
		Title:       title,
		Link:        safeLink(it.Link),
		Summary:     textutil.Truncate(textutil.StripHTML(body), maxSummaryLen),
		Author:      textutil.StripHTML(author),
		PublishedAt: published,
		Undated:     undated,
	}
}

// mediaDescription returns an item's Media RSS description, which is where
// YouTube puts a video's description (<media:group><media:description>).
func mediaDescription(it *gofeed.Item) string {
	for _, group := range it.Extensions["media"]["group"] {
		for _, d := range group.Children["description"] {
			if d.Value != "" {
				return d.Value
			}
		}
	}
	for _, d := range it.Extensions["media"]["description"] {
		if d.Value != "" {
			return d.Value
		}
	}
	return ""
}

// safeLink drops anything that isn't an http(s) URL (javascript:, data:, ...).
func safeLink(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.String()
}

// guid picks the most stable identifier the item offers.
func guid(it *gofeed.Item, title string) string {
	if it.GUID != "" {
		return it.GUID
	}
	if it.Link != "" {
		return it.Link
	}
	sum := sha1.Sum([]byte(title + it.Published))
	return hex.EncodeToString(sum[:])
}
