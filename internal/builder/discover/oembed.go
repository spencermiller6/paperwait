package discover

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// oembedProviders is the list of sites that describe their pages through
// oEmbed, from https://oembed.com/providers.json. Replace the file with a new
// download to update it.
//
//go:embed oembed_providers.json
var oembedProviders []byte

// An oembedProvider is a site's oEmbed address and the links it describes.
type oembedProvider struct {
	Name     string
	Endpoint string           // with any {format} filled in as json
	Schemes  []*regexp.Regexp // the links it describes
}

var providers = parseProviders(oembedProviders)

// parseProviders reads the oembed.com provider list, keeping the endpoints
// that say which links they describe.
func parseProviders(list []byte) []oembedProvider {
	var raw []struct {
		Name      string `json:"provider_name"`
		Endpoints []struct {
			Schemes []string `json:"schemes"`
			URL     string   `json:"url"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(list, &raw); err != nil {
		panic(fmt.Sprintf("oembed_providers.json: %v", err))
	}
	var out []oembedProvider
	for _, r := range raw {
		for _, e := range r.Endpoints {
			if len(e.Schemes) == 0 || e.URL == "" {
				continue
			}
			p := oembedProvider{Name: r.Name, Endpoint: strings.ReplaceAll(e.URL, "{format}", "json")}
			for _, s := range e.Schemes {
				p.Schemes = append(p.Schemes, schemePattern(s))
			}
			out = append(out, p)
		}
	}
	return out
}

// schemePattern turns an oEmbed URL scheme, where * stands for anything,
// into a pattern matching the whole link.
func schemePattern(scheme string) *regexp.Regexp {
	return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(scheme), `\*`, ".*") + "$")
}

// provider returns the provider that describes link, if one does.
func provider(list []oembedProvider, link string) (oembedProvider, bool) {
	for _, p := range list {
		for _, s := range p.Schemes {
			if s.MatchString(link) {
				return p, true
			}
		}
	}
	return oembedProvider{}, false
}

// oembed asks p's oEmbed endpoint about link, for its title and p's name.
func (f *Finder) oembed(ctx context.Context, p oembedProvider, link string) (Page, error) {
	u, err := url.Parse(p.Endpoint)
	if err != nil {
		return Page{}, err
	}
	q := u.Query()
	q.Set("url", link)
	q.Set("format", "json")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Page{}, err
	}
	req.Header.Set("User-Agent", f.UserAgent)
	resp, err := f.Client.Do(req)
	if err != nil {
		return Page{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Page{}, fmt.Errorf("%s: unexpected status %s", u, resp.Status)
	}
	var answer struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&answer); err != nil {
		return Page{}, err
	}
	title := oneLine(answer.Title)
	if title == "" {
		return Page{}, fmt.Errorf("%s: no title", u)
	}
	return Page{Title: title, Site: p.Name}, nil
}
