// Package site is the frame every page of paperwait's web UI shares: its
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

	"paperwait/internal/reader"
	"paperwait/internal/reader/theme"
	"paperwait/internal/store"
)

//go:embed templates/*
var templates embed.FS

// Name is the program's name as the web UI shows it, in page titles,
// headings and the installed app.
const Name = "paperwait"

// SourceURL is where the web UI says its source code is, as the AGPL asks of
// a program people use over a network. A modified version should point it at
// its own source.
const SourceURL = "https://github.com/spencermiller6/paperwait"

// funcs are available in every template.
var funcs = template.FuncMap{
	// name is Name.
	"name": func() string { return Name },
	// sourceURL is SourceURL.
	"sourceURL": func() string { return SourceURL },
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

// Dates shows dates and times the way the account r is signed in to chose.
func (s *Site) Dates(r *http.Request) (reader.Dates, error) {
	set, err := s.Store(r).GetSettings(r.Context())
	return reader.DatesOf(set), err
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
	Title   string
	Nav     string // which nav link is current: the reader's name for it, or its Label in Menu
	Menu    []Link // the site's links, for a site other than the reader's; nil for the reader's own
	Bare    bool   // leaves out the nav, for the login page
	Parent  *Link  // the page listing what this one shows, named above its heading
	Sidebar *Pages // listed in the sidebar, with the page's sections under the current one
	Notice  string
	Error   string
	Warning string // shown at the bottom of the page
	Data    any

	SiteName string // what the bar and page titles call the site, if not Name

	ThemeCSS  template.CSS // the chosen theme's colours
	CustomCSS template.CSS // the user's own CSS, after everything else
	Motion    string       // the account's motion setting, one of Motions, unless set already
	Links     string       // where the links to the site's pages go, one of LinkPlaces, unless set already
	Help      string       // whether help text shows, one of HelpChoices, unless set already
}

// Pages are the pages listed in the sidebar under the current page's link,
// such as each feed's under Feeds, with the page's own sections under the
// one it belongs to.
type Pages struct {
	Links []PageLink
}

// A PageLink is one of the pages listed in the sidebar.
type PageLink struct {
	URL  string
	Name string
	Here bool // the one the page belongs to, which its sections go under
}

// Motions are the choices for whether the UI moves, such as the top bar
// sliding away while scrolling down. Automatic moves unless the device is
// set to reduce motion. Without motion the top bar stays put.
var Motions = []Choice{{"auto", "Automatic"}, {"on", "On"}, {"off", "Off"}}

// A Choice is one of a setting's values, and what to call it.
type Choice struct {
	Value string
	Name  string
}

// LinkPlaces are the choices for where the links to the site's pages go:
// in the top bar, or in the sidebar with each page's sections under its
// link, leaving the top bar to a ☰ and the site's name.
var LinkPlaces = []Choice{{"bar", "Top bar"}, {"sidebar", "Sidebar"}}

// HelpChoices are the choices for whether pages show their help text:
// hints under fields, introductions, what an empty list could hold, and
// labels beside icons, like the dates by an edition's arrows. Pages mark
// them with the class help.
var HelpChoices = []Choice{{"show", "Show"}, {"hide", "Hide"}}

// HomePages are the choices for the page the site's address opens: any of
// the pages the top bar or sidebar links to.
var HomePages = []Choice{{"editions", "Editions"}, {"saved", "Saved"}, {"feeds", "Feeds"},
	{"filters", "Filters"}, {"settings", "Settings"}}

// DateOrders are the choices for the order dates are shown in.
var DateOrders = []Choice{{reader.MDY, "Month first"}, {reader.DMY, "Day first"}, {reader.YMD, "Year first"}}

// Clocks are the choices for how times are shown.
var Clocks = []Choice{{reader.Clock12, "12-hour"}, {reader.Clock24, "24-hour"}}

// SavedPlaces are the choices for where a newly saved story goes in its
// folder: first or last.
var SavedPlaces = []Choice{{"top", "Top"}, {"bottom", "Bottom"}}

// homePaths are the addresses of HomePages.
var homePaths = map[string]string{"editions": "/editions", "saved": "/saved", "feeds": "/feeds",
	"filters": "/settings/filters", "settings": "/settings"}

// HomePath is the address of home, one of HomePages; Editions' for any other.
func HomePath(home string) string {
	if path, ok := homePaths[home]; ok {
		return path
	}
	return homePaths["editions"]
}

// ChoiceName returns what to call v, and whether it's one of choices.
func ChoiceName(choices []Choice, v string) (string, bool) {
	for _, c := range choices {
		if c.Value == v {
			return c.Name, true
		}
	}
	return "", false
}

// A Link is a page to link to and what to call it.
type Link struct {
	URL   string
	Label string
}

// Render writes the page t, drawn in the shared layout.
func (s *Site) Render(w http.ResponseWriter, r *http.Request, t *template.Template, p Page) {
	q := r.URL.Query()
	p.Notice = q.Get("msg")
	p.Warning = q.Get("warn")
	if p.Error == "" {
		p.Error = q.Get("err")
	}
	set, themes, err := s.Appearance(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	p.ThemeCSS = template.CSS(theme.CSS(set.Theme, themes))
	p.CustomCSS = template.CSS(SafeCSS(set.CustomCSS))
	if p.Motion == "" {
		p.Motion = set.Motion
	}
	if p.Links == "" {
		p.Links = set.Links
	}
	if p.Help == "" {
		p.Help = set.Help
	}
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
	redirectWith(w, r, path, url.Values{"msg": {notice}})
}

// RedirectWarn is Redirect with a warning as well, shown at the bottom of
// the page.
func RedirectWarn(w http.ResponseWriter, r *http.Request, path, notice, warning string) {
	redirectWith(w, r, path, url.Values{"msg": {notice}, "warn": {warning}})
}

// RedirectErr is Redirect for a problem the user can fix, such as a bad schedule.
func RedirectErr(w http.ResponseWriter, r *http.Request, path, problem string) {
	redirectWith(w, r, path, url.Values{"err": {problem}})
}

// A query or "#fragment" on path is kept along with the messages; empty
// ones are left out.
func redirectWith(w http.ResponseWriter, r *http.Request, path string, messages url.Values) {
	for key, v := range messages {
		if v[0] == "" {
			delete(messages, key)
		}
	}
	if len(messages) > 0 {
		before, fragment, found := strings.Cut(path, "#")
		sep := "?"
		if strings.Contains(before, "?") {
			sep = "&"
		}
		path = before + sep + messages.Encode()
		if found {
			path += "#" + fragment
		}
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// ClientIP is the address r came from: the X-Real-IP header's, when r came
// through a web server on this machine (which must set the header itself,
// replacing any the browser sent), or else the connection's.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if real := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); real != nil {
			return real.String()
		}
	}
	return host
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
