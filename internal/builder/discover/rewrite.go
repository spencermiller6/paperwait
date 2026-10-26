package discover

import (
	"net/url"
	"strings"
)

// A rewriter knows where one site keeps the feed for a page of it, without
// having to load the page. It returns the feed's address, or "" if u isn't a
// page it knows.
type rewriter func(u *url.URL) string

var rewriters = []rewriter{youtube, reddit, github}

// rewrite returns the feeds known sites keep for u, unchecked.
func rewrite(u *url.URL) []Feed {
	for _, r := range rewriters {
		if feed := r(u); feed != "" {
			return []Feed{{URL: feed}}
		}
	}
	return nil
}

// site returns u's host without "www." (or another given prefix), lower case.
func site(u *url.URL, prefixes ...string) string {
	host := strings.ToLower(u.Hostname())
	for _, p := range append(prefixes, "www.") {
		host = strings.TrimPrefix(host, p)
	}
	return host
}

// segments splits u's path into its non-empty parts.
func segments(u *url.URL) []string {
	return strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
}

// youtube: a channel by its ID (/channel/UC…) or a playlist. Channels by
// @handle announce their feed, so the page finds it.
func youtube(u *url.URL) string {
	if site(u, "m.") != "youtube.com" {
		return ""
	}
	const feeds = "https://www.youtube.com/feeds/videos.xml?"
	parts := segments(u)
	switch {
	case len(parts) >= 2 && parts[0] == "channel":
		return feeds + url.Values{"channel_id": {parts[1]}}.Encode()
	case len(parts) == 1 && parts[0] == "playlist" && u.Query().Get("list") != "":
		return feeds + url.Values{"playlist_id": {u.Query().Get("list")}}.Encode()
	}
	return ""
}

// reddit: a subreddit or user, as /r/name or /user/name.
func reddit(u *url.URL) string {
	if site(u, "old.") != "reddit.com" {
		return ""
	}
	parts := segments(u)
	if len(parts) < 2 || (parts[0] != "r" && parts[0] != "user" && parts[0] != "u") {
		return ""
	}
	return "https://www.reddit.com/" + parts[0] + "/" + parts[1] + "/.rss"
}

// github: a repository's releases.
func github(u *url.URL) string {
	parts := segments(u)
	if site(u) != "github.com" || len(parts) < 2 {
		return ""
	}
	return "https://github.com/" + parts[0] + "/" + parts[1] + "/releases.atom"
}
