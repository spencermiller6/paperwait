package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"myfeed/internal/store"
)

// Every filter is available everywhere: it's on or off by default, and each
// feed and source can turn it on or off for itself. All of them are listed
// on the Filters page, /filters, where each is on or off by default. A feed
// and a source have their own list too, /feeds/{id}/filters and
// /feeds/{id}/sources/{sid}/filters, where each filter can be turned on or
// off for just that feed or source; their own pages show only the filters
// that apply there. A filter is edited on a page under the list it was
// reached from, Base+"/{fid}", with "new" in place of {fid} to add one.
// Under a feed or source, the page's on/off choice is that feed's or
// source's, and a filter added there starts off by default and on just there.

// filterScope is the list of filters a page is under: everything, a
// feed's or a source's.
type filterScope struct {
	Feed   store.Feed   // zero for the Filters page
	Source store.Source // zero unless a source's
	Base   string       // the list: Base+"/new", Base+"/{fid}"
	Owner  string       // the feed's or source's own page, at its filters
	Where  string       // the feed's or source's name
	Nav    string       // which nav link is current
}

// Title names the scope's list.
func (sc filterScope) Title() string {
	if sc.Feed.ID == 0 {
		return "Filters"
	}
	return "Filters for " + sc.Where
}

// scopeFromPath works out which page the requested filter URL is under,
// writing a 404 and returning false if that feed or source doesn't exist.
func (s *Server) scopeFromPath(w http.ResponseWriter, r *http.Request) (filterScope, bool) {
	if r.PathValue("id") == "" {
		return filterScope{Base: "/filters", Nav: "filters"}, true
	}
	if r.PathValue("sid") == "" {
		f, ok := s.feedFromPath(w, r)
		return filterScope{Feed: f, Base: feedPath(f) + "/filters", Owner: feedPath(f) + "/settings#filters", Where: f.Name, Nav: "feeds"}, ok
	}
	f, src, ok := s.sourceFromPath(w, r)
	return filterScope{Feed: f, Source: src, Base: sourcePath(f, src.ID) + "/filters", Owner: sourcePath(f, src.ID) + "#filters",
		Where: src.DisplayName(), Nav: "feeds"}, ok
}

// scopeChoices are the scope's own choices and those of the level above
// (the feed's, for a source), and names that level; none for the Filters page.
func (s *Server) scopeChoices(r *http.Request, sc filterScope) (own, above store.Choices, from string, err error) {
	if sc.Feed.ID == 0 {
		return nil, nil, "", nil
	}
	feed, err := s.Store.FeedChoices(r.Context(), sc.Feed.ID)
	if err != nil || sc.Source.ID == 0 {
		return feed, nil, "", err
	}
	bySource, err := s.Store.SourceChoices(r.Context(), sc.Feed.ID)
	return bySource[sc.Source.ID], feed, sc.Feed.Name, err
}

// scopeChoice is the scope's own choice about a filter.
func (s *Server) scopeChoice(r *http.Request, sc filterScope, f store.Filter) (filterChoice, error) {
	own, above, from, err := s.scopeChoices(r, sc)
	return choiceOf(f, own, above, from), err
}

// filterList is what the "filterlist" template needs: every filter, with
// where it's on (on the Filters page) or the scope's choice about it.
type filterList struct {
	Scope   filterScope
	Rows    []filterRow    // on the Filters page
	Choices []filterChoice // under a feed or source
}

// filtersPage lists every filter, under a feed or source with its choices.
func (s *Server) filtersPage(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	filters, err := s.Store.ListFilters(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	list := filterList{Scope: scope}
	if scope.Feed.ID == 0 {
		uses, err := s.Store.FilterUses(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		list.Rows = filterRows(filters, uses)
	} else {
		own, above, from, err := s.scopeChoices(r, scope)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, f := range filters {
			list.Choices = append(list.Choices, choiceOf(f, own, above, from))
		}
	}
	s.render(w, r, "filterlist", page{Title: scope.Title(), Nav: scope.Nav, Data: list})
}

// saveFilterChoices saves a feed's or source's choices from its list.
func (s *Server) saveFilterChoices(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	filters, err := s.Store.ListFilters(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	own, _, _, err := s.scopeChoices(r, scope)
	if err == nil {
		c := readChoices(r, filters, own)
		if scope.Source.ID != 0 {
			err = s.Store.SetSourceChoices(r.Context(), scope.Source.ID, c)
		} else {
			err = s.Store.SetFeedChoices(r.Context(), scope.Feed.ID, c)
		}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, scope.Owner, "Saved the filters for "+scope.Where+".")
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
	s.render(w, r, "filter", page{Title: title, Nav: scope.Nav, Error: problem, Data: form})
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
	redirect(w, r, scope.Base, fmt.Sprintf("%s the %s filter.", verb, saved.Name))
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
	redirect(w, r, scope.Base, fmt.Sprintf("Deleted the %s filter.", f.Name))
}

// ---- listing filters ----

// filterRow is a filter on the Filters page, with where it's on.
type filterRow struct {
	store.Filter
	Summary string // such as "off by default · on for 1 feed and 2 sources"
	Unused  bool   // off by default, and not turned on anywhere
}

// filterRows lists every filter for the Filters page.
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

// ---- filters on a feed's or source's page ----

// filterChoice is a filter with a feed's or source's own choice about it.
type filterChoice struct {
	store.Filter
	Choice  string // "inherit", "on" or "off"
	Default bool   // whether "inherit" means on
	From    string // where the default comes from, such as "Filters"
}

// On reports whether the filter is on there, by its choice or default.
func (c filterChoice) On() bool {
	if c.Choice == "inherit" {
		return c.Default
	}
	return c.Choice == "on"
}

// filtersPanel is what a feed's or source's page shows about filters: the
// ones it turns on or off itself, which it can change there, and the ones on
// there by default. The rest are on its own list of filters.
type filtersPanel struct {
	Chosen []filterChoice
	AlsoOn []filterChoice
	List   string // URL of its list of filters; empty before it's saved
}

// feedFilters builds a feed's panel. A feed not created yet (ID zero) has no
// list of filters to link to.
func feedFilters(filters []store.Filter, f store.Feed, own store.Choices) filtersPanel {
	var p filtersPanel
	if f.ID != 0 {
		p.List = feedPath(f) + "/filters"
	}
	p.add(filters, own, nil, "")
	return p
}

// sourceFilters builds a source's panel, where a filter's default may come
// from the feed. A source not added yet (ID zero) has no list of filters to
// link to.
func sourceFilters(filters []store.Filter, f store.Feed, src store.Source, feedOwn, own store.Choices) filtersPanel {
	var p filtersPanel
	if src.ID != 0 {
		p.List = sourcePath(f, src.ID) + "/filters"
	}
	p.add(filters, own, feedOwn, f.Name)
	return p
}

func (p *filtersPanel) add(filters []store.Filter, own, above store.Choices, from string) {
	for _, fl := range filters {
		switch c := choiceOf(fl, own, above, from); {
		case c.Choice != "inherit":
			p.Chosen = append(p.Chosen, c)
		case c.Default:
			p.AlsoOn = append(p.AlsoOn, c)
		}
	}
}

// choiceOf pairs a filter with a feed's or source's own choice. above holds
// the level above's choices (the feed's, for a source) or nil, and from
// names it.
func choiceOf(f store.Filter, own, above store.Choices, from string) filterChoice {
	c := filterChoice{Filter: f, Choice: "inherit", Default: f.Enabled, From: "Filters"}
	if on, ok := above[f.ID]; ok {
		c.Default, c.From = on, from
	}
	if on, ok := own[f.ID]; ok {
		c.Choice = map[bool]string{true: "on", false: "off"}[on]
	}
	return c
}

// readChoices applies the filter_<id> fields posted for any of filters to a
// feed's or source's saved choices: "inherit" drops a choice, "on" or "off"
// makes one. Filters not posted keep their choice.
func readChoices(r *http.Request, filters []store.Filter, saved store.Choices) store.Choices {
	out := store.Choices{}
	for id, on := range saved {
		out[id] = on
	}
	for _, f := range filters {
		switch r.FormValue("filter_" + strconv.FormatInt(f.ID, 10)) {
		case "inherit":
			delete(out, f.ID)
		case "on":
			out[f.ID] = true
		case "off":
			out[f.ID] = false
		}
	}
	return out
}

// panelChoices are the filter choices a feed's or source's page shows: as
// saved, with the ones it showed as posted after a rejected save.
func panelChoices(r *http.Request, problem string, offered func(store.Choices) filtersPanel, saved store.Choices) filtersPanel {
	p := offered(saved)
	if problem != "" {
		for i := range p.Chosen {
			if v := r.FormValue("filter_" + strconv.FormatInt(p.Chosen[i].ID, 10)); v != "" {
				p.Chosen[i].Choice = v
			}
		}
	}
	return p
}
