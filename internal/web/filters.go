package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"myfeed/internal/store"
)

// Filters belong to everything (listed on the settings page), to one feed
// (on its settings page) or to one source (on its page), and each is edited
// on a filter page under where it belongs: /settings/filters/{fid},
// /feeds/{id}/filters/{fid} or /feeds/{id}/sources/{sid}/filters/{fid}, with
// "new" in place of {fid} to add one. Whether a filter from above is on for a
// particular feed or source is chosen on that feed's or source's page.

// filterScope is where a filter page's filters belong.
type filterScope struct {
	FeedID, SourceID int64
	Base             string // URL of its filters: Base+"/new", Base+"/{fid}"
	Back             string // the page listing them
	Where            string // "every feed", or the feed's or source's name
	EnabledLabel     string // what the "on" checkbox means here
}

// scopeFromPath works out where the filters of the requested URL belong,
// writing a 404 and returning false if that feed or source doesn't exist.
func (s *Server) scopeFromPath(w http.ResponseWriter, r *http.Request) (filterScope, bool) {
	if r.PathValue("id") == "" {
		return filterScope{Base: "/settings/filters", Back: "/settings#filters", Where: "every feed",
			EnabledLabel: "On for every feed"}, true
	}
	if r.PathValue("sid") == "" {
		f, ok := s.feedFromPath(w, r)
		return filterScope{FeedID: f.ID, Base: feedPath(f) + "/filters", Back: feedPath(f) + "/settings#filters",
			Where: f.Name, EnabledLabel: "On for this feed's sources"}, ok
	}
	f, src, ok := s.sourceFromPath(w, r)
	return filterScope{SourceID: src.ID, Base: sourcePath(f, src.ID) + "/filters", Back: sourcePath(f, src.ID) + "#filters",
		Where: src.DisplayName(), EnabledLabel: "On"}, ok
}

// filterForm is what the "filter" template needs.
type filterForm struct {
	store.Filter
	Scope filterScope
	New   bool
	Post  string // where the form posts
}

func (s *Server) filterFromPath(w http.ResponseWriter, r *http.Request, scope filterScope) (store.Filter, bool) {
	id, err := strconv.ParseInt(r.PathValue("fid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Filter{}, false
	}
	filters, err := s.Store.ListFilters(r.Context())
	if err != nil {
		s.fail(w, err)
		return store.Filter{}, false
	}
	for _, f := range filters {
		// Only reachable through where it belongs.
		if f.ID == id && f.FeedID == scope.FeedID && f.SourceID == scope.SourceID {
			return f, true
		}
	}
	http.NotFound(w, r)
	return store.Filter{}, false
}

func (s *Server) newFilterPage(w http.ResponseWriter, r *http.Request) {
	if scope, ok := s.scopeFromPath(w, r); ok {
		s.renderFilterForm(w, r, scope, store.Filter{Action: store.Hide, Field: store.FieldLink, Match: store.MatchContains,
			Enabled: true, FeedID: scope.FeedID, SourceID: scope.SourceID}, "")
	}
}

func (s *Server) filterPage(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	if f, ok := s.filterFromPath(w, r, scope); ok {
		s.renderFilterForm(w, r, scope, f, "")
	}
}

func (s *Server) renderFilterForm(w http.ResponseWriter, r *http.Request, scope filterScope, f store.Filter, problem string) {
	form := filterForm{Filter: f, Scope: scope, New: f.ID == 0, Post: scope.Base}
	title := "Add a filter"
	if !form.New {
		form.Post += "/" + strconv.FormatInt(f.ID, 10)
		title = f.Name
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "filter", page{Title: title, Nav: "settings", Error: problem, Data: form})
}

// saveFilter adds a filter (no {fid}) or changes one from the posted form.
func (s *Server) saveFilter(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	f := store.Filter{FeedID: scope.FeedID, SourceID: scope.SourceID}
	if r.PathValue("fid") != "" {
		if f, ok = s.filterFromPath(w, r, scope); !ok {
			return
		}
	}
	f.Name = strings.TrimSpace(r.FormValue("name"))
	f.Action, f.Field, f.Match = r.FormValue("action"), r.FormValue("field"), r.FormValue("match")
	f.Pattern = strings.TrimSpace(r.FormValue("pattern"))
	f.Enabled = r.FormValue("enabled") == "on"
	saved, err := s.Store.SaveFilter(r.Context(), f)
	switch {
	case errors.Is(err, store.ErrExists):
		s.renderFilterForm(w, r, scope, f, fmt.Sprintf("There's already a filter called %q here.", f.Name))
		return
	case err != nil && f.Check() != nil:
		s.renderFilterForm(w, r, scope, f, capitalize(f.Check().Error())+".")
		return
	case err != nil:
		s.fail(w, err)
		return
	}
	verb := "Saved"
	if f.ID == 0 {
		verb = "Added"
	}
	redirect(w, r, scope.Back, fmt.Sprintf("%s the %s filter.", verb, saved.Name))
}

func (s *Server) deleteFilter(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	f, ok := s.filterFromPath(w, r, scope)
	if !ok {
		return
	}
	if err := s.Store.DeleteFilter(r.Context(), f.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	redirect(w, r, scope.Back, fmt.Sprintf("Deleted the %s filter.", f.Name))
}

// ---- choosing filters for a feed or source ----

// filterChoice is a filter from above on a feed's or source's page, with
// that page's own choice about it.
type filterChoice struct {
	store.Filter
	Choice  string // "inherit", "on" or "off"
	Default bool   // whether "inherit" means on
	From    string // where the default comes from, such as "Settings"
}

// filtersPanel is what a feed's or source's page shows about filters: the
// ones from above it can turn on or off, and its own.
type filtersPanel struct {
	Choices []filterChoice
	Own     []store.Filter
	Base    string // URL of its own filters
}

// feedFilters builds a feed's panel: shared filters, and the feed's own. A
// feed not created yet (ID zero) has no own filters to show.
func feedFilters(filters []store.Filter, f store.Feed, own store.Choices) filtersPanel {
	var p filtersPanel
	if f.ID != 0 {
		p.Base = feedPath(f) + "/filters"
	}
	for _, fl := range filters {
		switch {
		case fl.Shared():
			p.Choices = append(p.Choices, choiceOf(fl, own, nil, ""))
		case fl.FeedID == f.ID:
			p.Own = append(p.Own, fl)
		}
	}
	return p
}

// sourceFilters builds a source's panel: shared filters (whose default may
// come from the feed), the feed's own filters, and the source's own. A source
// not added yet (ID zero) has no own filters to show.
func sourceFilters(filters []store.Filter, f store.Feed, src store.Source, feedOwn, own store.Choices) filtersPanel {
	var p filtersPanel
	if src.ID != 0 {
		p.Base = sourcePath(f, src.ID) + "/filters"
	}
	for _, fl := range filters {
		switch {
		case fl.SourceID != 0:
			if fl.SourceID == src.ID {
				p.Own = append(p.Own, fl)
			}
		case fl.Shared() || fl.FeedID == f.ID:
			c := choiceOf(fl, own, feedOwn, f.Name+"'s settings")
			if !fl.Shared() {
				c.From = f.Name
			}
			p.Choices = append(p.Choices, c)
		}
	}
	return p
}

// choiceOf pairs a filter with a page's own choice. above holds the level
// above's choices (the feed's, for a source) or nil, and from names it.
func choiceOf(f store.Filter, own, above store.Choices, from string) filterChoice {
	c := filterChoice{Filter: f, Choice: "inherit", Default: f.Enabled, From: "Settings"}
	if on, ok := above[f.ID]; ok {
		c.Default, c.From = on, from
	}
	if on, ok := own[f.ID]; ok {
		c.Choice = map[bool]string{true: "on", false: "off"}[on]
	}
	return c
}

// readChoices reads the filter_<id> fields posted with a feed's or source's
// form, for the filters its page offered. Filters not mentioned (such as ones
// added since the page was shown) are left to inherit.
func readChoices(r *http.Request, offered []filterChoice) store.Choices {
	out := store.Choices{}
	for _, c := range offered {
		switch r.FormValue("filter_" + strconv.FormatInt(c.ID, 10)) {
		case "on":
			out[c.ID] = true
		case "off":
			out[c.ID] = false
		}
	}
	return out
}

// panelChoices are the filter choices a feed's or source's page shows: as
// posted, after a rejected save, else as saved.
func panelChoices(r *http.Request, problem string, offered func(store.Choices) filtersPanel, saved store.Choices) filtersPanel {
	if problem == "" {
		return offered(saved)
	}
	return offered(readChoices(r, offered(nil).Choices))
}
