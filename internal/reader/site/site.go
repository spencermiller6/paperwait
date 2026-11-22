// Package site is the frame every page of myfeed's web UI shares: its
// layout, the chosen theme and custom CSS, and the helpers pages use to
// render, redirect and fail. The reader's pages and management's are both
// drawn in it.
package site

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/reader/theme"
	"myfeed/internal/store"
)

//go:embed templates/*
var templates embed.FS

// Name is what the web UI calls myfeed, in page titles, headings and the
// installed app. Commands, settings and files keep the name myfeed.
const Name = "myfeed"

// funcs are available in every template.
var funcs = template.FuncMap{
	// name is Name.
	"name": func() string { return Name },
	// list bundles values to pass to a nested template, such as a feed's
	// path along with one of its sections.
	"list": func(vals ...any) []any { return vals },
}

// Parse makes a page's template: the shared layout, with the named files
// from fsys, the page itself last.
func Parse(name string, fsys fs.FS, files ...string) *template.Template {
	t := template.Must(template.New(name).Funcs(funcs).ParseFS(templates, "templates/layout.html.tmpl"))
	return template.Must(t.ParseFS(fsys, files...))
}

// A Site renders pages in the shared frame.
type Site struct {
	store *store.Store // the whole store; pages only see an account's part of it
	Log   *slog.Logger
}

// New is a Site over the whole store st, giving each request the part of it
// that belongs to the account it's signed in to (see WithAccount).
func New(st *store.Store, log *slog.Logger) Site { return Site{store: st, Log: log} }

type accountKey struct{}

// WithAccount marks a request's context as signed in to the account.
func WithAccount(ctx context.Context, account int64) context.Context {
	return context.WithValue(ctx, accountKey{}, account)
}

// AccountOf is the account a request's context is signed in to, or zero.
func AccountOf(ctx context.Context) int64 {
	id, _ := ctx.Value(accountKey{}).(int64)
	return id
}

// Store is the part of the store that belongs to the account r is signed in
// to; with none, it has nothing in it.
func (s *Site) Store(r *http.Request) *store.Store { return s.store.As(AccountOf(r.Context())) }

// Accounts is the whole store, for what works across accounts: logging in,
// and the accounts themselves.
func (s *Site) Accounts() *store.Store { return s.store }

// Page is what every template receives. Notice and Error come from the
// query string so they survive the redirect after a form post.
type Page struct {
	Title  string
	Nav    string // which nav link is current
	Bare   bool   // leaves out the nav, for the login page
	Trail  []Link // the pages above this one, outermost first, then this one (its URL unused; an empty Label leaves it out)
	Notice string
	Error  string
	Data   any

	ThemeCSS  template.CSS // the chosen theme's colours
	CustomCSS template.CSS // the user's own CSS, after everything else

	crumbs string // the Breadcrumbs setting
}

// A Link is a page to link to and what to call it.
type Link struct {
	URL   string
	Label string
}

// How much of a page's trail shows above it (store.Settings.Breadcrumbs).
const (
	CrumbsFull = "full" // every page above it, and its own name
	CrumbsBack = "back" // a back link to the page it's under
)

// Up is the page this one is under, for a back link; nil if there's none.
func (p Page) Up() *Link {
	if len(p.Trail) < 2 {
		return nil
	}
	return &p.Trail[len(p.Trail)-2]
}

// Above is the trail's pages above this one, to show in full before Here;
// none if the setting is CrumbsBack or nothing is above it.
func (p Page) Above() []Link {
	if p.crumbs == CrumbsBack || len(p.Trail) < 2 {
		return nil
	}
	return p.Trail[:len(p.Trail)-1]
}

// Here is what the trail calls this page.
func (p Page) Here() string { return p.Trail[len(p.Trail)-1].Label }

// Render writes the page t, drawn in the shared layout.
func (s *Site) Render(w http.ResponseWriter, r *http.Request, t *template.Template, p Page) {
	q := r.URL.Query()
	p.Notice = q.Get("msg")
	if p.Error == "" {
		p.Error = q.Get("err")
	}
	set, themes, err := s.Appearance(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	p.ThemeCSS = template.CSS(theme.CSS(set.Theme, themes))
	p.crumbs = set.Breadcrumbs
	p.CustomCSS = template.CSS(SafeCSS(set.CustomCSS))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "layout", p); err != nil {
		s.Log.Error("render", "page", t.Name(), "err", err)
	}
}

// Appearance returns the account's settings along with its imported themes,
// ready to use.
func (s *Site) Appearance(r *http.Request) (store.Settings, []theme.Theme, error) {
	st, ctx := s.Store(r), r.Context()
	set, err := st.GetSettings(ctx)
	if err != nil {
		return set, nil, err
	}
	stored, err := st.ListThemes(ctx)
	if err != nil {
		return set, nil, err
	}
	themes := make([]theme.Theme, len(stored))
	for i, t := range stored {
		themes[i] = theme.Scheme{Name: t.Name, Author: t.Author, Variant: t.Variant, Palette: t.Palette}.Theme(t.Slug)
	}
	return set, themes, nil
}

// SafeCSS keeps custom CSS from ending the <style> element it's put in.
func SafeCSS(css string) string { return strings.ReplaceAll(css, "</", `<\/`) }

// Fail logs err and answers with a plain error.
func (s *Site) Fail(w http.ResponseWriter, err error) {
	s.Log.Error("web request failed", "err", err)
	http.Error(w, "Something went wrong.", http.StatusInternalServerError)
}

// FeedPath is the address of a feed's page.
func FeedPath(f store.Feed) string { return "/feeds/" + strconv.FormatInt(f.ID, 10) }

// FeedFromPath loads the account's feed named by the {id} path segment,
// writing a 404 and returning false if it has none.
func (s *Site) FeedFromPath(w http.ResponseWriter, r *http.Request) (store.Feed, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Feed{}, false
	}
	f, err := s.Store(r).GetFeedByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return store.Feed{}, false
	} else if err != nil {
		s.Fail(w, err)
		return store.Feed{}, false
	}
	return f, true
}

// Redirect sends the browser to path after a form post, with a message to show there.
func Redirect(w http.ResponseWriter, r *http.Request, path, notice string) {
	redirectWith(w, r, path, "msg", notice)
}

// RedirectErr is Redirect for a problem the user can fix, such as a bad schedule.
func RedirectErr(w http.ResponseWriter, r *http.Request, path, problem string) {
	redirectWith(w, r, path, "err", problem)
}

// A query or "#fragment" on path is kept along with the message.
func redirectWith(w http.ResponseWriter, r *http.Request, path, key, text string) {
	if text != "" {
		before, fragment, found := strings.Cut(path, "#")
		sep := "?"
		if strings.Contains(before, "?") {
			sep = "&"
		}
		path = before + sep + url.Values{key: {text}}.Encode()
		if found {
			path += "#" + fragment
		}
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// Location loads an IANA zone, falling back to UTC.
func Location(tz string) *time.Location {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Serve serves h on addr until ctx is cancelled, then shuts down gracefully.
func Serve(ctx context.Context, addr string, h http.Handler, log *slog.Logger) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("web ui listening", "url", "http://"+ln.Addr().String())

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
