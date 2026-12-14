package builder

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"paperwait/internal/builder/fetch"
	"paperwait/internal/store"
)

func TestAddSource(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		io.WriteString(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Wire</title>
			<item><guid>1</guid><title>news</title><link>https://example.com/1</link></item></channel></rss>`)
	}))
	defer rss.Close()
	p := &Builder{Store: st, Fetcher: fetch.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *", "UTC")

	// A new source is stored and fetched straight away.
	src, stats, added, err := p.AddSource(ctx, st, f.ID, store.SourceFields{URL: rss.URL})
	if err != nil || !added || stats.NewItems != 1 || src.URL != rss.URL || src.LastFetchedAt.IsZero() {
		t.Fatalf("add: %+v %+v added=%v err=%v", src, stats, added, err)
	}
	// Again, it's already there, and isn't fetched.
	if _, stats, added, err := p.AddSource(ctx, st, f.ID, store.SourceFields{URL: rss.URL}); err != nil || added || stats.Sources != 0 {
		t.Errorf("add twice: %+v added=%v err=%v", stats, added, err)
	}
	// One that can't be fetched is still added, with what went wrong.
	down := "http://127.0.0.1:1/feed"
	src, stats, added, err = p.AddSource(ctx, st, f.ID, store.SourceFields{URL: down})
	if err != nil || !added || stats.Failed != 1 || src.LastError == "" {
		t.Errorf("add unreachable: %+v %+v added=%v err=%v", src, stats, added, err)
	}

	// Addresses that aren't on the web are turned away, and nothing is stored.
	for _, tt := range []struct {
		fields store.SourceFields
		want   string
	}{
		{store.SourceFields{}, "a source needs a link"},
		{store.SourceFields{URL: "javascript:alert(1)"}, "isn't a web address"},
		{store.SourceFields{URL: "ftp://example.com/feed"}, "isn't a web address"},
		{store.SourceFields{URL: "https://example.com/feed", SiteURL: "ftp://x"}, `the website "ftp://x"`},
	} {
		if _, _, _, err := p.AddSource(ctx, st, f.ID, tt.fields); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("add %+v: %v, want %q", tt.fields, err, tt.want)
		}
	}
	if srcs, _ := st.ListSources(ctx, f.ID); len(srcs) != 2 {
		t.Errorf("%d sources, want 2", len(srcs))
	}
}

// A source whose feed has moved for good follows it, keeping its stories,
// unless its feed has a source there already or it's an email source.
func TestSourceMoves(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/feed", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<rss version="2.0"><channel><title>Wire</title><item><guid>1</guid><title>news</title></item></channel></rss>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, path := range []string{"/old", "/taken", "/feeds/abc.xml"} {
		mux.Handle(path, http.RedirectHandler(srv.URL+"/feed", http.StatusMovedPermanently))
	}
	p := &Builder{Store: st, Fetcher: fetch.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), KTN: srv.URL}

	f, _ := st.CreateFeed(ctx, "Morning", "0 6 * * *", "UTC")
	src, stats, _, err := p.AddSource(ctx, st, f.ID, store.SourceFields{URL: srv.URL + "/old"})
	if err != nil || src.URL != srv.URL+"/feed" || stats.NewItems != 1 {
		t.Fatalf("moved: %+v %+v err=%v", src, stats, err)
	}
	// The feed has a source at /feed now, so /taken can't move there.
	if src, _, _, err = p.AddSource(ctx, st, f.ID, store.SourceFields{URL: srv.URL + "/taken"}); err != nil || src.URL != srv.URL+"/taken" {
		t.Errorf("taken: %+v err=%v", src, err)
	}
	other, _ := st.CreateFeed(ctx, "Evening", "0 18 * * *", "UTC")
	email := srv.URL + "/feeds/abc.xml"
	if src, _, _, err = p.AddSource(ctx, st, other.ID, store.SourceFields{URL: email}); err != nil || src.URL != email {
		t.Errorf("email: %+v err=%v", src, err)
	}
}
