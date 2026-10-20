package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"myfeed/internal/store"
)

// Every filter is available everywhere: it's on or off by default (set on
// the settings page), and each feed (on its settings page) and source (on
// its page) can turn it on or off for itself. A filter is edited on a filter
// page under the page it was reached from: /settings/filters/{fid},
// /feeds/{id}/filters/{fid} or /feeds/{id}/sources/{sid}/filters/{fid}, with
// "new" in place of {fid} to add one. Under a feed or source, the page's
// on/off choice is that feed's or source's, and a filter added there starts
// off by default and on just there.

// filterScope is the page a filter page was reached from.
type filterScope struct {
	Feed   store.Feed   // zero on the settings page
	Source store.Source // zero unless reached from a source
	Base   string       // URL of its filter pages: Base+"/new", Base+"/{fid}"
	Back   string       // the page listing them
	Where  string       // "Settings", or the feed's or source's name
}

// level names the scope's kind, for the page's wording.
func (sc filterScope) Level() string {
	switch {
	case sc.Source.ID != 0:
		return "source"
	case sc.Feed.ID != 0:
		return "feed"
	}
	return ""
}

// scopeFromPath works out which page the requested filter URL is under,
// writing a 404 and returning false if that feed or source doesn't exist.
func (s *Server) scopeFromPath(w http.ResponseWriter, r *http.Request) (filterScope, bool) {
	if r.PathValue("id") == "" {
		return filterScope{Base: "/settings/filters", Back: "/settings#filters", Where: "Settings"}, true
	}
	if r.PathValue("sid") == "" {
		f, ok := s.feedFromPath(w, r)
		return filterScope{Feed: f, Base: feedPath(f) + "/filters", Back: feedPath(f) + "/settings#filters", Where: f.Name}, ok
	}
	f, src, ok := s.sourceFromPath(w, r)
	return filterScope{Feed: f, Source: src, Base: sourcePath(f, src.ID) + "/filters", Back: sourcePath(f, src.ID) + "#filters",
		Where: src.DisplayName()}, ok
}

// scopeChoice is the scope's own choice about a filter, as on its page's
// panel; the settings page has none.
func (s *Server) scopeChoice(r *http.Request, sc filterScope, f store.Filter) (filterChoice, error) {
	if sc.Feed.ID == 0 {
		return filterChoice{}, nil
	}
	feed, err := s.Store.FeedChoices(r.Context(), sc.Feed.ID)
	if err != nil || sc.Source.ID == 0 {
		return choiceOf(f, feed, nil, ""), err
	}
	bySource, err := s.Store.SourceChoices(r.Context(), sc.Feed.ID)
	return choiceOf(f, bySource[sc.Source.ID], feed, sc.Feed.Name+"'s settings"), err
}

// filterUse is a feed or source that chose to turn a filter on or off.
type filterUse struct {
	Name string
	Link string
}

// filterForm is what the "filter" template needs.
type filterForm struct {
	store.Filter
	Scope  filterScope
	New    bool
	Post   string       // where the form posts
	Choice filterChoice // the scope's own choice, under a feed or source
	OnFor  []filterUse
	OffFor []filterUse
}

func (s *Server) filterFromPath(w http.ResponseWriter, r *http.Request) (store.Filter, bool) {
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
		if f.ID == id {
			return f, true
		}
	}
	http.NotFound(w, r)
	return store.Filter{}, false
}

func (s *Server) newFilterPage(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	// On the settings page a new filter starts on everywhere; under a feed
	// or source, on just there.
	f := store.Filter{Action: store.Hide, Field: store.FieldLink, Match: store.MatchContains, Enabled: scope.Feed.ID == 0}
	c, err := s.scopeChoice(r, scope, f)
	if err != nil {
		s.fail(w, err)
		return
	}
	c.Choice = "on"
	s.renderFilterForm(w, r, scope, f, c, "")
}

func (s *Server) filterPage(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	f, ok := s.filterFromPath(w, r)
	if !ok {
		return
	}
	c, err := s.scopeChoice(r, scope, f)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.renderFilterForm(w, r, scope, f, c, "")
}

func (s *Server) renderFilterForm(w http.ResponseWriter, r *http.Request, scope filterScope, f store.Filter, c filterChoice, problem string) {
	form := filterForm{Filter: f, Scope: scope, New: f.ID == 0, Post: scope.Base, Choice: c}
	title := "Add a filter"
	if !form.New {
		form.Post += "/" + strconv.FormatInt(f.ID, 10)
		title = f.Name
		uses, err := s.Store.FilterUses(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, u := range uses[f.ID] {
			use := filterUse{Name: u.FeedName, Link: feedPath(store.Feed{ID: u.FeedID}) + "/settings#filters"}
			if u.SourceID != 0 {
				use = filterUse{Name: u.SourceName + " (in " + u.FeedName + ")", Link: sourcePath(store.Feed{ID: u.FeedID}, u.SourceID) + "#filters"}
			}
			if u.On {
				form.OnFor = append(form.OnFor, use)
			} else {
				form.OffFor = append(form.OffFor, use)
			}
		}
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "filter", page{Title: title, Nav: "settings", Error: problem, Data: form})
}

// saveFilter adds a filter (no {fid}) or changes one from the posted form.
// On the settings page the form sets whether it's on by default; under a
// feed or source, that feed's or source's choice.
func (s *Server) saveFilter(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	var f store.Filter
	if r.PathValue("fid") != "" {
		if f, ok = s.filterFromPath(w, r); !ok {
			return
		}
	}
	f.Name = strings.TrimSpace(r.FormValue("name"))
	f.Action, f.Field, f.Match = r.FormValue("action"), r.FormValue("field"), r.FormValue("match")
	f.Pattern = strings.TrimSpace(r.FormValue("pattern"))
	if scope.Feed.ID == 0 {
		f.Enabled = r.FormValue("enabled") == "on"
	}
	choice := r.FormValue("choice")
	rejected := func(problem string) {
		c, err := s.scopeChoice(r, scope, f)
		if err != nil {
			s.fail(w, err)
			return
		}
		if choice != "" {
			c.Choice = choice
		}
		s.renderFilterForm(w, r, scope, f, c, problem)
	}
	saved, err := s.Store.SaveFilter(r.Context(), f)
	switch {
	case errors.Is(err, store.ErrExists):
		rejected(fmt.Sprintf("There's already a filter called %q. Filter names are shared by every feed and source.", f.Name))
		return
	case err != nil && f.Check() != nil:
		rejected(capitalize(f.Check().Error()) + ".")
		return
	case err != nil:
		s.fail(w, err)
		return
	}
	if scope.Feed.ID != 0 {
		if err := s.saveScopeChoice(r, scope, saved.ID, choice); err != nil {
			s.fail(w, err)
			return
		}
	}
	verb := "Saved"
	if f.ID == 0 {
		verb = "Added"
	}
	redirect(w, r, scope.Back, fmt.Sprintf("%s the %s filter.", verb, saved.Name))
}

// saveScopeChoice saves a feed's or source's "inherit", "on" or "off" choice
// about a filter.
func (s *Server) saveScopeChoice(r *http.Request, scope filterScope, filterID int64, choice string) error {
	ctx := r.Context()
	switch {
	case choice != "on" && choice != "off" && scope.Source.ID != 0:
		return s.Store.ClearSourceChoice(ctx, scope.Source.ID, filterID)
	case choice != "on" && choice != "off":
		return s.Store.ClearFeedChoice(ctx, scope.Feed.ID, filterID)
	case scope.Source.ID != 0:
		return s.Store.SetSourceChoice(ctx, scope.Source.ID, filterID, choice == "on")
	}
	return s.Store.SetFeedChoice(ctx, scope.Feed.ID, filterID, choice == "on")
}

func (s *Server) deleteFilter(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	f, ok := s.filterFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteFilter(r.Context(), f.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	redirect(w, r, scope.Back, fmt.Sprintf("Deleted the %s filter.", f.Name))
}

// ---- listing filters ----

// filterRow is a filter in the settings page's list, with where it's on.
type filterRow struct {
	store.Filter
	Summary string // such as "off by default · on for 1 feed and 2 sources"
	Unused  bool   // off by default, and not turned on anywhere
}

// filterRows lists every filter for the settings page.
func filterRows(filters []store.Filter, uses map[int64][]store.Use) []filterRow {
	var out []filterRow
	for _, f := range filters {
		var feeds, sources [2]int // [off, on]
		for _, u := range uses[f.ID] {
			i := 0
			if u.On {
				i = 1
			}
			if u.SourceID != 0 {
				sources[i]++
			} else {
				feeds[i]++
			}
		}
		row := filterRow{Filter: f}
		if f.Enabled {
			row.Summary = "on by default"
			if n := places(feeds[0], sources[0]); n != "" {
				row.Summary += " · off for " + n
			}
		} else {
			row.Summary = "off by default"
			if n := places(feeds[1], sources[1]); n != "" {
				row.Summary += " · on for " + n
			} else {
				row.Summary += " · not on anywhere"
				row.Unused = true
			}
		}
		out = append(out, row)
	}
	return out
}

// places counts feeds and sources, as in "1 feed and 2 sources"; empty for none.
func places(feeds, sources int) string {
	var parts []string
	if feeds > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", feeds, plural(feeds, "feed", "feeds")))
	}
	if sources > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", sources, plural(sources, "source", "sources")))
	}
	return strings.Join(parts, " and ")
}

// ---- choosing filters for a feed or source ----

// filterChoice is a filter on a feed's or source's page, with that page's
// own choice about it.
type filterChoice struct {
	store.Filter
	Choice  string // "inherit", "on" or "off"
	Default bool   // whether "inherit" means on
	From    string // where the default comes from, such as "Settings"
}

// On reports whether the filter is on for the page, by its choice or default.
func (c filterChoice) On() bool {
	if c.Choice == "inherit" {
		return c.Default
	}
	return c.Choice == "on"
}

// filtersPanel is what a feed's or source's page shows about filters: first
// the ones on there or chosen there, then the others, collapsed.
type filtersPanel struct {
	Here   []filterChoice
	Others []filterChoice
	Base   string // URL of its filter pages; empty before it's saved
}

// All is every filter the panel offers.
func (p filtersPanel) All() []filterChoice {
	return append(p.Here[:len(p.Here):len(p.Here)], p.Others...)
}

func (p *filtersPanel) add(c filterChoice) {
	if c.On() || c.Choice != "inherit" {
		p.Here = append(p.Here, c)
	} else {
		p.Others = append(p.Others, c)
	}
}

// feedFilters builds a feed's panel. A feed not created yet (ID zero) has no
// filter pages to link to.
func feedFilters(filters []store.Filter, f store.Feed, own store.Choices) filtersPanel {
	var p filtersPanel
	if f.ID != 0 {
		p.Base = feedPath(f) + "/filters"
	}
	for _, fl := range filters {
		p.add(choiceOf(fl, own, nil, ""))
	}
	return p
}

// sourceFilters builds a source's panel, where a filter's default may come
// from the feed. A source not added yet (ID zero) has no filter pages to
// link to.
func sourceFilters(filters []store.Filter, f store.Feed, src store.Source, feedOwn, own store.Choices) filtersPanel {
	var p filtersPanel
	if src.ID != 0 {
		p.Base = sourcePath(f, src.ID) + "/filters"
	}
	for _, fl := range filters {
		p.add(choiceOf(fl, own, feedOwn, f.Name+"'s settings"))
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
	return offered(readChoices(r, offered(nil).All()))
}
