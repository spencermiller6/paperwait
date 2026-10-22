// Package web serves a browser UI for managing feeds and reading editions.
package web

import (
	"context"
	"embed"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"myfeed/internal/pipeline"
	"myfeed/internal/store"
	"myfeed/internal/theme"
)

//go:embed templates/*
var templates embed.FS

// pages maps a page name to its template, each combined with the shared layout.
var pages = map[string]*template.Template{}

// funcs are available in every template.
var funcs = template.FuncMap{
	// list bundles values to pass to a nested template, such as a feed's
	// path along with one of its sections.
	"list": func(vals ...any) []any { return vals },
}

func init() {
	for _, name := range []string{"editions", "feeds", "feed", "feedform", "source", "settings", "filter", "filterlist"} {
		pages[name] = template.Must(template.New(name).Funcs(funcs).ParseFS(templates, "templates/layout.html.tmpl",
			"templates/schedule.html.tmpl", "templates/filters.html.tmpl", "templates/transfer.html.tmpl",
			"templates/"+name+".html.tmpl"))
	}
}

type Server struct {
	Store    *store.Store
	Pipeline *pipeline.Pipeline
	Log      *slog.Logger
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.editions)
	mux.HandleFunc("GET /editions/{id}", s.edition)
	mux.HandleFunc("POST /editions/{id}/delete", s.deleteEdition)

	mux.HandleFunc("GET /settings", s.settingsPage)
	mux.HandleFunc("POST /settings", s.saveSettings)
	mux.HandleFunc("GET /settings/export", s.exportConfig)
	mux.HandleFunc("POST /settings/import", s.importConfig)
	mux.HandleFunc("POST /settings/theme", s.chooseTheme)
	mux.HandleFunc("POST /settings/themes", s.importTheme)
	mux.HandleFunc("POST /settings/themes/{slug}/delete", s.deleteTheme)
	mux.HandleFunc("POST /settings/css", s.saveCustomCSS)
	mux.HandleFunc("POST /settings/fields", s.createField)
	mux.HandleFunc("POST /settings/fields/restore", s.restoreField)
	mux.HandleFunc("POST /settings/fields/{fid}", s.renameField)
	mux.HandleFunc("POST /settings/fields/{fid}/move", s.moveField)
	mux.HandleFunc("POST /settings/fields/{fid}/delete", s.deleteField)
	// Every filter, and a feed's or source's choices about them.
	for _, base := range []string{"/settings/filters", "/feeds/{id}/filters", "/feeds/{id}/sources/{sid}/filters"} {
		mux.HandleFunc("GET "+base, s.filtersPage)
		if base != "/settings/filters" {
			mux.HandleFunc("POST "+base+"/choices", s.saveFilterChoices)
		}
		mux.HandleFunc("GET "+base+"/new", s.newFilterPage)
		mux.HandleFunc("POST "+base, s.saveFilter)
		mux.HandleFunc("GET "+base+"/{fid}", s.filterPage)
		mux.HandleFunc("POST "+base+"/{fid}", s.saveFilter)
		mux.HandleFunc("POST "+base+"/{fid}/delete", s.deleteFilter)
	}

	mux.HandleFunc("GET /feeds", s.feeds)
	mux.HandleFunc("GET /feeds/new", s.newFeedPage)
	mux.HandleFunc("POST /feeds", s.createFeed)
	mux.HandleFunc("POST /fetch", s.fetchAll)
	mux.HandleFunc("GET /feeds/{id}", s.feed)
	mux.HandleFunc("GET /feeds/{id}/settings", s.feedSettingsPage)
	mux.HandleFunc("GET /feeds/{id}/opml", s.downloadOPML)
	mux.HandleFunc("POST /feeds/{id}", s.updateFeed)
	mux.HandleFunc("POST /feeds/{id}/delete", s.deleteFeed)
	mux.HandleFunc("GET /feeds/{id}/sources/new", s.newSourcePage)
	mux.HandleFunc("POST /feeds/{id}/sources", s.createSource)
	mux.HandleFunc("GET /feeds/{id}/sources/{sid}", s.sourcePage)
	mux.HandleFunc("POST /feeds/{id}/sources/{sid}", s.updateSource)
	mux.HandleFunc("POST /feeds/{id}/sources/{sid}/delete", s.deleteSource)
	mux.HandleFunc("POST /feeds/{id}/sources/move", s.moveSource)
	mux.HandleFunc("POST /feeds/{id}/sources/transfer", s.transferSources)
	mux.HandleFunc("POST /feeds/{id}/sections", s.createSection)
	mux.HandleFunc("POST /feeds/{id}/sections/{sid}", s.updateSection)
	mux.HandleFunc("POST /feeds/{id}/sections/{sid}/move", s.moveSection)
	mux.HandleFunc("POST /feeds/{id}/sections/{sid}/delete", s.deleteSection)
	mux.HandleFunc("POST /feeds/{id}/fetch", s.fetchFeed)
	mux.HandleFunc("POST /feeds/{id}/preview", s.preview)
	mux.HandleFunc("POST /feeds/{id}/publish", s.publish)
	mux.HandleFunc("GET /feeds/{id}/blocks/{end}", s.block)

	// Reject form posts made from other sites, which a browser would
	// otherwise send along with any login credentials for this one.
	return http.NewCrossOriginProtection().Handler(mux)
}

// ListenAndServe serves until ctx is cancelled, then shuts down gracefully.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	s.Log.Info("web ui listening", "url", "http://"+ln.Addr().String())

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// page is what every template receives. Notice and Error come from the
// query string so they survive the redirect after a form post.
type page struct {
	Title  string
	Nav    string // which nav link is current
	Notice string
	Error  string
	Data   any

	ThemeCSS  template.CSS // the chosen theme's colours
	CustomCSS template.CSS // the user's own CSS, after everything else
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, p page) {
	q := r.URL.Query()
	p.Notice = q.Get("msg")
	if p.Error == "" {
		p.Error = q.Get("err")
	}
	set, themes, err := s.appearance(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	p.ThemeCSS = template.CSS(theme.CSS(set.Theme, themes))
	p.CustomCSS = template.CSS(safeCSS(set.CustomCSS))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pages[name].ExecuteTemplate(w, "layout", p); err != nil {
		s.Log.Error("render", "page", name, "err", err)
	}
}

// redirect sends the browser to path after a form post, with a message to show there.
func redirect(w http.ResponseWriter, r *http.Request, path, notice string) {
	redirectWith(w, r, path, "msg", notice)
}

// redirectErr is redirect for a problem the user can fix, such as a bad schedule.
func redirectErr(w http.ResponseWriter, r *http.Request, path, problem string) {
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

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.Log.Error("web request failed", "err", err)
	http.Error(w, "Something went wrong.", http.StatusInternalServerError)
}

// location loads an IANA zone, falling back to UTC.
func location(tz string) *time.Location {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}
