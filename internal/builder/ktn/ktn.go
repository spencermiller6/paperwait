// Package ktn makes email sources with Kill the Newsletter
// (https://kill-the-newsletter.com), which gives each feed it makes an email
// address and turns the mail sent there into the feed's entries. An email
// source is one of its feeds, fetched like any other; paperwait only asks it
// to make the feed, and to delete it again.
package ktn

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// A Client asks the Kill the Newsletter server at Base, such as
// https://kill-the-newsletter.com, to make and delete feeds.
type Client struct {
	Base      string
	HTTP      *http.Client
	UserAgent string
}

// Create makes a feed called title and returns its URL.
func (c *Client) Create(ctx context.Context, title string) (string, error) {
	resp, err := c.do(ctx, http.MethodPost, "/feeds", url.Values{"title": {title}})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Kill the Newsletter couldn't make a feed: %s", resp.Status)
	}
	var made struct {
		Feed string `json:"feed"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&made); err != nil {
		return "", fmt.Errorf("Kill the Newsletter's answer: %w", err)
	}
	if _, ok := c.id(made.Feed); !ok {
		return "", fmt.Errorf("Kill the Newsletter made a feed at an unexpected address, %q", made.Feed)
	}
	return made.Feed, nil
}

// Delete deletes the feed at feedURL, so its address takes no more mail.
// A feed that's already gone counts as deleted.
func (c *Client) Delete(ctx context.Context, feedURL string) error {
	id, ok := c.id(feedURL)
	if !ok {
		return fmt.Errorf("%s isn't a Kill the Newsletter feed", feedURL)
	}
	resp, err := c.do(ctx, http.MethodDelete, "/feeds/"+id, nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	// It answers a deletion by sending the browser home.
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("Kill the Newsletter couldn't delete the feed: %s", resp.Status)
	}
	return nil
}

// Owns reports whether feedURL is one of the server's feeds.
func (c *Client) Owns(feedURL string) bool {
	_, ok := c.id(feedURL)
	return ok
}

// Address is the email address of the feed at feedURL, or "" if it isn't
// one of the server's.
func (c *Client) Address(feedURL string) string {
	id, ok := c.id(feedURL)
	if !ok {
		return ""
	}
	u, _ := url.Parse(feedURL)
	return id + "@" + u.Hostname()
}

// SettingsURL is the page where the feed at feedURL can be deleted by hand.
func (c *Client) SettingsURL(feedURL string) string {
	return strings.TrimSuffix(feedURL, ".xml")
}

// id is the feed's ID in a URL such as https://host/feeds/ID.xml at the
// server.
func (c *Client) id(feedURL string) (string, bool) {
	base := strings.TrimRight(c.Base, "/")
	if base == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(feedURL, base+"/feeds/")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, ".xml")
	return id, ok && id != "" && !strings.ContainsAny(id, "/?#@")
}

// do sends a request to the server as its own pages do: they mark every
// request that changes something as coming from them, and the server
// refuses any that isn't.
func (c *Client) do(ctx context.Context, method, path string, form url.Values) (*http.Response, error) {
	if c.Base == "" {
		return nil, errors.New("paperwait isn't set up to make email sources")
	}
	base := strings.TrimRight(c.Base, "/")
	req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("CSRF-Protection", "true")
	req.Header.Set("Origin", req.URL.Scheme+"://"+req.URL.Host)
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	// Don't follow its redirects: the answer is in the first response.
	client := *cmp.Or(c.HTTP, http.DefaultClient)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if uerr, ok := errors.AsType[*url.Error](err); ok {
		err = fmt.Errorf("couldn't reach Kill the Newsletter at %s (%w)", base, uerr.Err)
	}
	return resp, err
}
