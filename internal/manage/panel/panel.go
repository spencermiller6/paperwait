// Package panel is management's web pages: the control panel for feeds,
// sources, sections, fields, filters, color and CSS themes and settings, and importing
// and exporting them. It only coordinates, calling on the builder and the
// reader for what they own.
package panel

import (
	"embed"
	"html/template"
	"net/http"
	"strconv"

	"paperwait/internal/builder"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

//go:embed templates/*
var templates embed.FS

// pages maps a page name to its template, with the partials pages share.
var pages = map[string]*template.Template{}

func init() {
	for _, name := range []string{"feeds", "failing", "feed", "feedform", "source", "email", "settings", "account", "filter", "filterlist", "add"} {
		pages[name] = site.Parse(name, templates, "templates/schedule.html.tmpl", "templates/filters.html.tmpl",
			"templates/transfer.html.tmpl", "templates/"+name+".html.tmpl")
	}
}

// A Server serves management's pages.
type Server struct {
	site.Site
	Builder *builder.Builder
	Deliver *deliver.Deliverer // for confirming where editions are emailed; nil sends nothing
}

// Register adds management's pages to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /settings", s.settingsPage)
	mux.HandleFunc("POST /settings", s.saveSettings)
	mux.HandleFunc("POST /settings/email/confirm", s.confirmEmail)
	mux.HandleFunc("POST /settings/themes", s.importTheme)
	mux.HandleFunc("GET /settings/themes/{slug}/export", s.exportTheme)
	mux.HandleFunc("POST /settings/themes/{slug}/delete", s.deleteTheme)
	mux.HandleFunc("POST /settings/designs", s.importDesign)
	mux.HandleFunc("GET /settings/designs/{slug}/export", s.exportDesign)
	mux.HandleFunc("POST /settings/designs/{slug}/delete", s.deleteDesign)
	mux.HandleFunc("GET /account", s.accountPage)
	mux.HandleFunc("GET /account/export", s.exportConfig)
	mux.HandleFunc("POST /account/import", s.importConfig)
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

	mux.HandleFunc("GET /add", s.addPage)
	mux.HandleFunc("GET /add/to", s.addTo)
	mux.HandleFunc("POST /add/save", s.saveLink)
	mux.HandleFunc("GET /feeds", s.feeds)
	mux.HandleFunc("GET /feeds/new", s.newFeedPage)
	mux.HandleFunc("GET /feeds/failing", s.failing)
	mux.HandleFunc("POST /feeds", s.createFeed)
	mux.HandleFunc("POST /feeds/move", s.moveFeed)
	mux.HandleFunc("POST /feeds/ticked", s.deleteTicked)
	mux.HandleFunc("GET /feeds/{id}", s.feed)
	mux.HandleFunc("GET /feeds/{id}/settings", s.feedSettingsPage)
	mux.HandleFunc("GET /feeds/{id}/opml", s.downloadOPML)
	mux.HandleFunc("POST /feeds/{id}", s.updateFeed)
	mux.HandleFunc("POST /feeds/{id}/delete", s.deleteFeed)
	mux.HandleFunc("POST /feeds/{id}/pin", s.pinFeed)
	mux.HandleFunc("GET /feeds/{id}/sources/new", s.newSourcePage)
	mux.HandleFunc("POST /feeds/{id}/sources", s.createSource)
	mux.HandleFunc("POST /feeds/{id}/sources/find", s.findFeed)
	mux.HandleFunc("GET /feeds/{id}/sources/new-email", s.newEmailPage)
	mux.HandleFunc("POST /feeds/{id}/sources/email", s.createEmailSource)
	mux.HandleFunc("GET /feeds/{id}/sources/{sid}", s.sourcePage)
	mux.HandleFunc("POST /feeds/{id}/sources/{sid}", s.updateSource)
	mux.HandleFunc("POST /feeds/{id}/sources/{sid}/delete", s.deleteSource)
	mux.HandleFunc("POST /feeds/{id}/sources/{sid}/find", s.findFeed)
	mux.HandleFunc("POST /feeds/{id}/sources/move", s.moveSource)
	mux.HandleFunc("POST /feeds/{id}/sources/transfer", s.transferSources)
	mux.HandleFunc("POST /feeds/{id}/sections", s.createSection)
	mux.HandleFunc("POST /feeds/{id}/sections/{sid}", s.renameSection)
	mux.HandleFunc("POST /feeds/{id}/sections/{sid}/move", s.moveSection)
	mux.HandleFunc("POST /feeds/{id}/sections/{sid}/delete", s.deleteSection)
}

// A page's parent is the page that lists what it shows, by what owns what
// rather than how it was reached: a feed is listed on "Feeds", a source on its
// feed, a filter on "Filters", and a feed's or source's filter choices on it.
// Forms for something new have the parent it will have; pages that aren't
// one thing (Failing sources, Add a source) have none.

// feedsParent is a feed's parent.
var feedsParent = &site.Link{URL: "/feeds", Label: "Feeds"}

// filtersParent is a filter's parent.
var filtersParent = &site.Link{URL: "/settings/filters", Label: "Filters"}

// feedParent is the parent of what's in feed f.
func feedParent(f store.Feed) *site.Link { return &site.Link{URL: site.FeedPath(f), Label: f.Name} }

// render writes the named page in the shared frame.
func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, p site.Page) {
	// The pages under "Feeds" list every feed in the sidebar, marking the one
	// a page about a feed (with its ID in its path) is about.
	if p.Nav == "feeds" && p.Sidebar == nil {
		feeds, err := s.Store(r).ListFeeds(r.Context())
		if err != nil {
			s.Fail(w, err)
			return
		}
		here, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		p.Sidebar = &site.Pages{}
		for _, f := range feeds {
			p.Sidebar.Links = append(p.Sidebar.Links, site.PageLink{URL: site.FeedPath(f), Name: f.Name, Here: f.ID == here})
		}
	}
	s.Render(w, r, pages[name], p)
}
