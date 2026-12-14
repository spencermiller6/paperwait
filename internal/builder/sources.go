package builder

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"paperwait/internal/store"
)

// IsWebURL reports whether s is an absolute http(s) address.
func IsWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// hostOf is the host of a source's URL, for logs. The rest of a URL can hold
// a secret, such as a subscriber's token or a password, so logs never show
// it whole.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// move points src at to, where its feed has moved for good, if to is set.
// An email source stays put, as its address is how it's known; so does one
// whose feed has a source at to already.
func (p *Builder) move(ctx context.Context, src store.Source, to string) error {
	if to == "" || to == src.URL || p.EmailAddress(src.URL) != "" {
		return nil
	}
	moved, err := p.Store.ChangeSourceURL(ctx, src.ID, to)
	if moved {
		p.Log.Info("source moved", "source", src.ID, "from", hostOf(src.URL), "to", hostOf(to))
	}
	return err
}

// CheckSource checks a source's addresses: it needs a feed URL, and it and
// any website have to be web addresses.
func CheckSource(f store.SourceFields) error {
	switch {
	case f.URL == "":
		return errors.New("a source needs a link")
	case !IsWebURL(f.URL):
		return fmt.Errorf("%q isn't a web address. It should start with http:// or https://", f.URL)
	case f.SiteURL != "" && !IsWebURL(f.SiteURL):
		return fmt.Errorf("the website %q should start with http:// or https://", f.SiteURL)
	}
	return nil
}

// AddSource checks a source and adds it to the feed in st (an account's part
// of the store), then fetches it, so its stories and any problem with its
// address show straight away. It returns the source as it is after the fetch
// and how the fetch went. added is false, and nothing is fetched, if the feed
// has a source at that URL already; a section not in the feed is
// store.ErrNotFound.
func (p *Builder) AddSource(ctx context.Context, st *store.Store, feedID int64, f store.SourceFields) (src store.Source, stats RefreshStats, added bool, err error) {
	if err := CheckSource(f); err != nil {
		return store.Source{}, RefreshStats{}, false, err
	}
	if added, err = st.AddSource(ctx, feedID, f); err != nil || !added {
		return store.Source{}, RefreshStats{}, added, err
	}
	if src, err = sourceAt(ctx, st, feedID, f.URL); err != nil {
		return store.Source{}, RefreshStats{}, true, err
	}
	if stats, err = p.Refresh(ctx, []store.Source{src}); err != nil {
		return src, stats, true, err
	}
	// By ID, as the fetch may have moved it to another URL.
	src, err = st.SourceIn(ctx, feedID, src.ID)
	return src, stats, true, err
}

// sourceAt is the feed's source at url.
func sourceAt(ctx context.Context, st *store.Store, feedID int64, url string) (store.Source, error) {
	sources, err := st.ListSources(ctx, feedID)
	if err != nil {
		return store.Source{}, err
	}
	for _, src := range sources {
		if src.URL == url {
			return src, nil
		}
	}
	return store.Source{}, fmt.Errorf("source %q: %w", url, store.ErrNotFound)
}
