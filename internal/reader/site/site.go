// Package site is the frame every page of Paperwait's web UI shares: its
// layout, the chosen color and CSS themes, and the helpers pages use to
// render, redirect and fail. The reader's pages and management's are both
// drawn in it.
package site

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/reader"
	"paperwait/internal/reader/theme"
	"paperwait/internal/store"
)

//go:embed templates/*
var templates embed.FS

//go:embed static
var static embed.FS

// Static serves the files under /static/ that every page's frame uses: the
// icons, and the font of the site's name. Browsers fetch them without the
// session cookie, or on the login page, so they're served without a login.
func Static() http.Handler {
	files := http.FileServerFS(static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Embedded files have no date to check for changes by, so without
		// this each page would fetch the font again.
		w.Header().Set("Cache-Control", "max-age=86400")
		files.ServeHTTP(w, r)
	})
}

// Name is the program's name as the web UI shows it, in page titles,
// headings and the installed app.
const Name = "Paperwait"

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
	// has says whether the list holds the value.
	"has": func(list []string, v string) bool { return slices.Contains(list, v) },
	// icon is the picture for one of ItemActions, shown on an item when the
	// action is pinned, or "more" for the ⋯ that opens an item's menu.
	"icon": func(action string) template.HTML { return icons[action] },
	// actionName is what to call one of ItemActions.
	"actionName": func(action string) string { name, _ := ChoiceName(ItemActions, action); return name },
	// pinned says whether the account shows the item action (one of
	// ItemActions) on its items instead of in their ⋯ menus. Render sets it
	// for each request.
	"pinned": func(action string) bool { return false },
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
	Nav     string     // which nav link is current: the reader's name for it, or its Label in Menu
	Menu    []Link     // the site's links, for a site other than the reader's; nil for the reader's own
	Bare    bool       // leaves out the nav, for the login page
	Private bool       // shows secrets, like a two-factor key, so leaves off the CSS theme, which could disguise the page
	Parent  *Link      // the page listing what this one shows, named above its heading
	Sidebar *Pages     // listed in the sidebar, with the page's sections under the current one
	Feed    int64      // the feed whose editions the page shows, if any, which a pinned feed's link is current on
	Pins    []PageLink // the feeds pinned to the site's links, before "Editions"; Render sets them
	Notice  string
	Error   string
	Warning string // shown at the bottom of the page
	Data    any

	SiteName string // what the bar and page titles call the site, if not Name

	ThemeCSS  template.CSS // the chosen color theme's colors
	DesignCSS template.CSS // the chosen CSS theme's stylesheet, after everything else
	Help      string       // whether help text shows, one of HelpChoices, unless set already
	Backdrop  string       // what happens to the page behind a popup, one of Backdrops
	Handles   string       // whether drag handles show, one of HandleChoices, unless set already
}

// Pages are the pages listed in the sidebar under the current page's link,
// such as each feed's under "Feeds", with the page's own sections under the
// one it belongs to.
type Pages struct {
	Links []PageLink
}

// A PageLink is one of the pages listed in the sidebar, or a feed pinned to
// the site's links.
type PageLink struct {
	URL  string
	Name string
	Here bool  // the one the page belongs to, which its sections go under
	Feed int64 // the feed whose editions it opens, if any
}

// A Choice is one of a setting's values, and what to call it.
type Choice struct {
	Value string
	Name  string
}

// HelpChoices are the choices for whether pages show their help text:
// hints under fields, introductions, what an empty list could hold, and
// labels beside icons, like the dates by an edition's arrows. Pages mark
// them with the class help.
var HelpChoices = []Choice{{"show", "Show"}, {"hide", "Hide"}}

// HandleChoices are the choices for whether items that can be dragged into
// another place show their ☰ handles.
var HandleChoices = []Choice{{"show", "Show"}, {"hide", "Hide"}}

// Backdrops are the choices for what happens to the page behind a popup,
// such as the one renaming a section.
var Backdrops = []Choice{{"off", "Off"}, {"blur", "Blur"}, {"dim", "Dim"}}

// HomePages are the choices for the page the site's address opens: any of
// the site's own pages the sidebar links to. A feed pinned there
// can be home too (see HomeChoices).
var HomePages = []Choice{{"editions", "Editions"}, {"saved", "Saved"}, {"feeds", "Feeds"},
	{"filters", "Filters"}, {"settings", "Settings"}}

// DateOrders are the choices for the order dates are shown in.
var DateOrders = []Choice{{reader.MDY, "Month first"}, {reader.DMY, "Day first"}, {reader.YMD, "Year first"}}

// Clocks are the choices for how times are shown.
var Clocks = []Choice{{reader.Clock12, "12-hour"}, {reader.Clock24, "24-hour"}}

// SavedPlaces are the choices for where a newly saved story goes in its
// folder: first or last.
var SavedPlaces = []Choice{{"top", "Top"}, {"bottom", "Bottom"}}

// PickFolders are the choices for whether saving a story from an edition
// opens its folder menu straight away.
var PickFolders = []Choice{{"on", "On"}, {"off", "Off"}}

// ItemActions are the actions on items (a feed, a source, a theme, a saved story...)
// that can be pinned to items: shown on each item instead of in its ⋯ menu.
// One setting places an action on every page it's on, and its name labels it
// everywhere. Any action can be pinned: one that needs more than a press,
// like choosing a folder, opens what it needs from its icon. "Select" is the
// item's checkbox, which stays left of it: pinned, it always shows;
// otherwise "Select" in a ⋯ menu ticks the item and shows every checkbox,
// until none is ticked. "Save", on a story in an edition, says where the
// story stands: once it's saved, its folder.
var ItemActions = []Choice{{"select", "Select"}, {"save", "Save"}, {"delete", "Delete"}, {"remove", "Remove"}, {"rename", "Rename"}, {"folder", "Move to folder"},
	{"section", "Section"}, {"move", "Move up and down"}, {"settings", "Settings"}, {"editions", "All editions"},
	{"feed", "Go to feed"}, {"email", "Email latest edition"}, {"export", "Export"}, {"pin", "Pin to sidebar"}, {"add", "Add source"}}

// icons are ItemActions' pictures (move has two, up and down), more,
// which opens an item's ⋯ menu, and menu, the top bar's ☰, drawn in the
// text color.
var icons = func() map[string]template.HTML {
	paths := map[string]string{
		"delete":   `<path d="M2.5 4h11M6 4V2.5h4V4M4 4l.7 9.5h6.6L12 4M6.5 7v4M9.5 7v4"/>`,
		"remove":   `<path d="M4 4l8 8M12 4l-8 8"/>`,
		"up":       `<path d="M8 13V3M4 7l4-4 4 4"/>`,
		"down":     `<path d="M8 3v10M4 9l4 4 4-4"/>`,
		"settings": `<path d="M2 4h12M2 12h12"/><circle cx="5" cy="4" r="1.8" fill="var(--paper)"/><circle cx="11" cy="12" r="1.8" fill="var(--paper)"/>`,
		"editions": `<rect x="3.5" y="2" width="9" height="12"/><path d="M5.5 5h5M5.5 8h5M5.5 11h3"/>`,
		"feed":     `<path d="M3 8h10M9 4l4 4-4 4"/>`,
		"pin":      `<path d="M6 2h4l-.5 4 2.5 2.5v1h-7v-1L6.5 6z"/><path d="M8 9.5V14"/>`,
		"email":    `<rect x="1.5" y="3.5" width="13" height="9" rx="1"/><path d="M2 4.5l6 4.5 6-4.5"/>`,
		"export":   `<path d="M8 2v8M4.5 6.5L8 10l3.5-3.5M2.5 13.5h11"/>`,
		"add":      `<path d="M8 3v10M3 8h10"/>`,
		"rename":   `<path d="M10.5 2.5l3 3L5.5 13.5H2.5v-3z"/>`,
		"folder":   `<path d="M1.5 3.5h4.5l1.5 2h7v7.5h-13z"/>`,
		"save":     `<path d="M4 2h8v12l-4-3-4 3z"/>`,
		"section":  `<path d="M2 3.5h12M2 8h12M2 12.5h7M11.5 10.5l2 2-2 2"/>`,
		"menu":     `<path d="M2 4h12"/><path d="M2 8h12"/><path d="M2 12h12"/>`,
		"more":     `<g fill="currentColor" stroke="none"><circle cx="3" cy="8" r="1.4"/><circle cx="8" cy="8" r="1.4"/><circle cx="13" cy="8" r="1.4"/></g>`,
	}
	out := map[string]template.HTML{}
	for name, path := range paths {
		out[name] = template.HTML(`<svg class="icon" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor"` +
			` stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` + path + `</svg>`)
	}
	return out
}()

// PinnedOnly keeps the pinned actions that are ItemActions, in their order.
func PinnedOnly(pinned []string) []string {
	var out []string
	for _, c := range ItemActions {
		if slices.Contains(pinned, c.Value) {
			out = append(out, c.Value)
		}
	}
	return out
}

// homePaths are the addresses of HomePages.
var homePaths = map[string]string{"editions": "/editions", "saved": "/saved", "feeds": "/feeds",
	"filters": "/settings/filters", "settings": "/settings"}

// HomeChoices are HomePages and the pinned feeds, each opening its latest edition.
func HomeChoices(pins []store.Feed) []Choice {
	out := slices.Clone(HomePages)
	for _, f := range pins {
		out = append(out, Choice{store.HomeFeed(f.ID), f.Name})
	}
	return out
}

// HomePath is the address of home, one of HomeChoices for the pinned
// feeds; the one for "Editions" for any other, such as a feed no longer pinned.
func HomePath(home string, pins []store.Feed) string {
	if path, ok := homePaths[home]; ok {
		return path
	}
	if id, ok := store.HomeFeedID(home); ok {
		for _, f := range pins {
			if f.ID == id {
				return LatestPath(f)
			}
		}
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

// contentPolicy has the browser load images, fonts and stylesheets only from
// the site itself or from within the page. A CSS theme can be a file from
// someone else, and one that loaded from an address could send what's on the
// page there.
const contentPolicy = "img-src 'self' data:; font-src 'self' data:; style-src 'self' 'unsafe-inline'"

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
	if !p.Private {
		design, err := s.Design(r, set.Design)
		if err != nil {
			s.Fail(w, err)
			return
		}
		p.DesignCSS = template.CSS(SafeCSS(design.CSS))
	}
	if p.Help == "" {
		p.Help = set.Help
	}
	p.Backdrop = set.Backdrop
	if p.Handles == "" {
		p.Handles = set.Handles
	}
	if p.Menu == nil && !p.Bare {
		if err := s.pin(r, &p); err != nil {
			s.Fail(w, err)
			return
		}
	}
	t, err = forAccount(t, set)
	if err != nil {
		s.Fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", contentPolicy)
	if err := t.ExecuteTemplate(w, "layout", p); err != nil {
		s.Log.Error("render", "page", t.Name(), "err", err)
	}
}

// pin adds the account's pinned feeds to the page's links. On a pinned
// feed's editions its link is the current one, with the page's sections
// under it; elsewhere, a pinned feed isn't listed in the sidebar again.
func (s *Site) pin(r *http.Request, p *Page) error {
	feeds, err := s.Store(r).PinnedFeeds(r.Context())
	if err != nil {
		return err
	}
	pinned := map[int64]bool{}
	for _, f := range feeds {
		pinned[f.ID] = true
		p.Pins = append(p.Pins, PageLink{URL: LatestPath(f), Name: f.Name, Here: f.ID == p.Feed, Feed: f.ID})
	}
	if pinned[p.Feed] {
		p.Nav, p.Sidebar = "", nil
		return nil
	}
	if p.Sidebar != nil {
		var links []PageLink
		for _, l := range p.Sidebar.Links {
			if !pinned[l.Feed] {
				links = append(links, l)
			}
		}
		p.Sidebar = &Pages{Links: links}
	}
	return nil
}

// LatestPath is the address of the feed's latest edition.
func LatestPath(f store.Feed) string { return fmt.Sprintf("/feeds/%d/latest", f.ID) }

// forAccount returns a copy of the page t that knows the account's pinned
// actions. The parsed original is never run, so it can always be copied.
func forAccount(t *template.Template, set store.Settings) (*template.Template, error) {
	t, err := t.Clone()
	if err != nil {
		return nil, err
	}
	return t.Funcs(template.FuncMap{
		"pinned": func(action string) bool { return slices.Contains(set.Pinned, action) },
	}), nil
}

// Drawer returns a function rendering the page t's templates on their own,
// for an account with the settings set, to put in what the page shows, like
// each story's actions in an edition.
func Drawer(t *template.Template, set store.Settings) (func(name string, data any) (template.HTML, error), error) {
	t, err := forAccount(t, set)
	if err != nil {
		return nil, err
	}
	return func(name string, data any) (template.HTML, error) {
		var buf strings.Builder
		if err := t.ExecuteTemplate(&buf, name, data); err != nil {
			return "", fmt.Errorf("draw %s: %w", name, err)
		}
		return template.HTML(buf.String()), nil
	}, nil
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

// Design returns the account's CSS theme with slug: a built-in one or
// one it imported. One that isn't found (such as a deleted one) is "Plain".
func (s *Site) Design(r *http.Request, slug string) (theme.Design, error) {
	if d, ok := theme.FindDesign(slug, nil); ok {
		return d, nil
	}
	d, err := s.Store(r).GetDesign(r.Context(), slug)
	if errors.Is(err, store.ErrNotFound) {
		return theme.Plain, nil
	}
	return DesignFrom(d), err
}

// Designs returns the account's imported CSS themes, by name.
func (s *Site) Designs(r *http.Request) ([]theme.Design, error) {
	stored, err := s.Store(r).ListDesigns(r.Context())
	designs := make([]theme.Design, len(stored))
	for i, d := range stored {
		designs[i] = DesignFrom(d)
	}
	return designs, err
}

// DesignFrom is a stored CSS theme as the UI uses it.
func DesignFrom(d store.Design) theme.Design {
	return theme.Design{Slug: d.Slug, Name: d.Name, Author: d.Author, CSS: d.CSS}
}

// SafeCSS keeps a CSS theme from ending the <style> element it's put in.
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

// Serve serves h on addr until ctx is canceled, then shuts down gracefully.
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
