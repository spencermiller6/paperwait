package discover

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// An RSSHub server makes feeds for sites that don't have good ones, such as
// YouTube channels. Its Radar rules say which of its feeds a site's pages
// correspond to: by domain, then subdomain ("." for none), a list of rules
// whose source paths, such as "/:username/videos", fill in a target, such as
// "/youtube/user/:username".
type radarRule struct {
	Title  string   `json:"title"`
	Source []string `json:"source"`
	Target string   `json:"target"`
}

// rsshub returns the feeds the RSSHub server at f.RSSHub has for u, unchecked.
func (f *Finder) rsshub(ctx context.Context, u *url.URL) []Feed {
	if f.RSSHub == "" {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return nil
	}
	base := strings.TrimRight(f.RSSHub, "/")
	body, _, err := f.get(ctx, base+"/api/radar/rules/"+url.PathEscape(domain))
	if err != nil {
		return nil
	}
	var bySubdomain map[string]json.RawMessage
	if json.Unmarshal(body, &bySubdomain) != nil {
		return nil
	}
	// "www." and no subdomain are the same site.
	sub := strings.TrimSuffix(strings.TrimSuffix(host, domain), ".")
	subs := []string{sub}
	switch sub {
	case "":
		subs = []string{".", "www"}
	case "www":
		subs = []string{"www", "."}
	}
	var out []Feed
	seen := map[string]bool{}
	for _, s := range subs {
		var rules []radarRule
		if json.Unmarshal(bySubdomain[s], &rules) != nil {
			continue
		}
		for _, r := range rules {
			for _, source := range r.Source {
				params, ok := matchPath(source, u.Path)
				if !ok {
					continue
				}
				if target, ok := fillTarget(r.Target, params); ok && !seen[target] {
					seen[target] = true
					out = append(out, Feed{URL: base + target, Title: r.Title})
				}
				break
			}
		}
	}
	return out
}

// matchPath matches a path against a rule's source, such as "/:username/videos",
// returning the values of its parameters. ":name?" may be missing and "*"
// matches the rest. Sources that need more (queries, patterns) never match.
func matchPath(source, path string) (map[string]string, bool) {
	want, got := pathParts(source), pathParts(path)
	params := map[string]string{}
	for i, w := range want {
		name, optional := strings.CutSuffix(strings.TrimPrefix(w, ":"), "?")
		param := strings.HasPrefix(w, ":")
		if w != "*" && (strings.ContainsAny(name, "?#(){}+*:") || (optional && !param)) {
			return nil, false // a query or a pattern
		}
		var v string
		if param && i < len(got) {
			var err error
			if v, err = url.PathUnescape(got[i]); err != nil {
				return nil, false
			}
		}
		switch {
		case w == "*":
			return params, true
		case param && optional:
			if i < len(got) {
				params[name] = v
			}
		case i >= len(got):
			return nil, false
		case param:
			params[name] = v
		case !strings.EqualFold(w, got[i]):
			return nil, false
		}
	}
	if len(got) > len(want) {
		return nil, false
	}
	return params, true
}

// pathParts splits a path into its non-empty parts.
func pathParts(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
}

// fillTarget puts params into a rule's target path, such as
// "/youtube/user/:username/:routeParams?", leaving out optional ones that
// weren't matched. It's false if a required one is missing.
func fillTarget(target string, params map[string]string) (string, bool) {
	var b strings.Builder
	for _, part := range pathParts(target) {
		if !strings.HasPrefix(part, ":") {
			b.WriteString("/" + part)
			continue
		}
		name, optional := strings.CutSuffix(part[1:], "?")
		v, ok := params[name]
		switch {
		case ok && v != "":
			b.WriteString("/" + url.PathEscape(v))
		case !optional:
			return "", false
		}
	}
	if b.Len() == 0 {
		return "", false
	}
	return b.String(), true
}
