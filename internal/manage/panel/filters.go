package panel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// Every filter is available everywhere: it's on or off by default, and each
// feed and source can turn it on or off for itself. All of them are listed
// under Settings, /settings/filters, where each is on or off by default. A feed
// and a source have their own list too, /feeds/{id}/filters and
// /feeds/{id}/sources/{sid}/filters, where each filter can be turned on or
// off for just that feed or source; their own pages show only the filters
// that apply there. A filter is edited on a page under the list it was
// reached from, Base+"/{fid}", with "new" in place of {fid} to add one. The
// page is the same from every list, defining the filter and whether it's on
// by default; added from a feed's or source's list, it can also be turned on
// there.

// filterScope is the list of filters a page is under: everything, a
// feed's or a source's.
type filterScope struct {
	Feed   store.Feed   // zero for Settings' list
	Source store.Source // zero unless a source's
	Base   string       // the list: Base+"/new", Base+"/{fid}"
	Owner  string       // the page it belongs to, at its filters
	Where  string       // "Settings", or the feed's or source's name
	Nav    string       // which nav link is current
	Parent *site.Link   // the list's parent: the feed or source, or none for Filters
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
		return filterScope{Base: "/settings/filters", Owner: "/settings#filters", Where: "Settings", Nav: "filters"}, true
	}
	if r.PathValue("sid") == "" {
		f, ok := s.FeedFromPath(w, r)
		owner := site.FeedPath(f) + "/settings#filters"
		return filterScope{Feed: f, Base: site.FeedPath(f) + "/filters", Owner: owner, Where: f.Name, Nav: "feeds",
			Parent: feedParent(f)}, ok
	}
	f, src, ok := s.sourceFromPath(w, r)
	owner := sourcePath(f, src.ID) + "#filters"
	return filterScope{Feed: f, Source: src, Base: sourcePath(f, src.ID) + "/filters", Owner: owner,
		Where: src.DisplayName(), Nav: "feeds", Parent: &site.Link{URL: sourcePath(f, src.ID), Label: src.DisplayName()}}, ok
}

// scopeChoices are the scope's own choices and those of the level above
// (the feed's, for a source), and names that level; none for the Filters page.
func (s *Server) scopeChoices(r *http.Request, sc filterScope) (own, above store.Choices, from string, err error) {
	if sc.Feed.ID == 0 {
		return nil, nil, "", nil
	}
	feed, err := s.Store(r).FeedChoices(r.Context(), sc.Feed.ID)
	if err != nil || sc.Source.ID == 0 {
		return feed, nil, "", err
	}
	bySource, err := s.Store(r).SourceChoices(r.Context(), sc.Feed.ID)
	return bySource[sc.Source.ID], feed, sc.Feed.Name, err
}

// filterList is what the "filterlist" template needs: every filter, with
// where it's on (under Settings) or the scope's choice about it.
type filterList struct {
	Scope   filterScope
	Rows    []filterRow    // under Settings
	Choices []filterChoice // under a feed or source
}

// filtersPage lists every filter, under a feed or source with its choices.
func (s *Server) filtersPage(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	filters, err := s.Store(r).ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	list := filterList{Scope: scope}
	if scope.Feed.ID == 0 {
		uses, err := s.Store(r).FilterUses(r.Context())
		if err != nil {
			s.Fail(w, err)
			return
		}
		list.Rows = filterRows(filters, uses)
	} else {
		own, above, from, err := s.scopeChoices(r, scope)
		if err != nil {
			s.Fail(w, err)
			return
		}
		for _, f := range filters {
			list.Choices = append(list.Choices, choiceOf(f, own, above, from))
		}
	}
	s.render(w, r, "filterlist", site.Page{Title: scope.Title(), Nav: scope.Nav, Data: list, Parent: scope.Parent})
}

// saveFilterChoices saves a feed's or source's choices from its list.
func (s *Server) saveFilterChoices(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	filters, err := s.Store(r).ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	own, _, _, err := s.scopeChoices(r, scope)
	if err == nil {
		c := readChoices(r, filters, own)
		if scope.Source.ID != 0 {
			err = s.Store(r).SetSourceChoices(r.Context(), scope.Source.ID, c)
		} else {
			err = s.Store(r).SetFeedChoices(r.Context(), scope.Feed.ID, c)
		}
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, scope.Base, "Saved the filters for "+scope.Where+".")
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
	Post   string // where the form posts
	Here   bool   // when adding one under a feed or source, turn it on there
	OnFor  []filterUse
	OffFor []filterUse
}

func (s *Server) filterFromPath(w http.ResponseWriter, r *http.Request) (store.Filter, bool) {
	id, err := strconv.ParseInt(r.PathValue("fid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Filter{}, false
	}
	filters, err := s.Store(r).ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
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
	if scope, ok := s.scopeFromPath(w, r); ok {
		f := store.Filter{Action: store.Hide, Field: store.FieldLink, Match: store.MatchContains}
		s.renderFilterForm(w, r, scope, f, true, "")
	}
}

func (s *Server) filterPage(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.scopeFromPath(w, r)
	if !ok {
		return
	}
	if f, ok := s.filterFromPath(w, r); ok {
		s.renderFilterForm(w, r, scope, f, false, "")
	}
}

func (s *Server) renderFilterForm(w http.ResponseWriter, r *http.Request, scope filterScope, f store.Filter, here bool, problem string) {
	form := filterForm{Filter: f, Scope: scope, New: f.ID == 0, Post: scope.Base, Here: here && scope.Feed.ID != 0}
	title := "Add a filter"
	if !form.New {
		form.Post += "/" + strconv.FormatInt(f.ID, 10)
		title = f.Name
		uses, err := s.Store(r).FilterUses(r.Context())
		if err != nil {
			s.Fail(w, err)
			return
		}
		for _, u := range uses[f.ID] {
			use := filterUse{Name: u.FeedName, Link: site.FeedPath(store.Feed{ID: u.FeedID}) + "/settings#filters"}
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
	s.render(w, r, "filter", site.Page{Title: title, Nav: scope.Nav, Error: problem, Data: form,
		Parent: filtersParent})
}

// saveFilter adds a filter (no {fid}) or changes one from the posted form.
// One added under a feed or source with "here" ticked is turned on there.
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
	f.Enabled = r.FormValue("enabled") == "on"
	here := f.ID == 0 && scope.Feed.ID != 0 && r.FormValue("here") == "on"
	// Name from rule fills in the name and shows the form again, unsaved;
	// saving without a name does the same fill, then saves.
	if f.Name == "" || r.FormValue("fill") == "name" {
		f.Name = f.Describe()
	}
	if r.FormValue("fill") == "name" {
		s.renderFilterForm(w, r, scope, f, here, "")
		return
	}
	saved, err := s.Store(r).SaveFilter(r.Context(), f)
	switch {
	case errors.Is(err, store.ErrExists):
		s.renderFilterForm(w, r, scope, f, here, fmt.Sprintf("There's already a filter called %q. Filter names are shared by every feed and source.", f.Name))
		return
	case err != nil && f.Check() != nil:
		s.renderFilterForm(w, r, scope, f, here, capitalize(f.Check().Error())+".")
		return
	case err == nil && here && scope.Source.ID != 0:
		err = s.Store(r).SetSourceChoice(r.Context(), scope.Source.ID, saved.ID, true)
	case err == nil && here:
		err = s.Store(r).SetFeedChoice(r.Context(), scope.Feed.ID, saved.ID, true)
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	verb := "Saved"
	if f.ID == 0 {
		verb = "Added"
	}
	site.Redirect(w, r, scope.Base+"/"+strconv.FormatInt(saved.ID, 10), fmt.Sprintf("%s the %s filter.", verb, saved.Name))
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
	if err := s.Store(r).DeleteFilter(r.Context(), f.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, scope.Base, fmt.Sprintf("Deleted the %s filter.", f.Name))
}

// ---- listing filters ----

// filterRow is a filter in Settings' list, with where it's on.
type filterRow struct {
	store.Filter
	Summary string // such as "off by default · on for 1 feed and 2 sources"
	Unused  bool   // off by default, and not turned on anywhere
}

// filterRows lists every filter for Settings' list.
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
	From    string // where the default comes from, such as "Settings"
}

// On reports whether the filter is on there, by its choice or default.
func (c filterChoice) On() bool {
	if c.Choice == "inherit" {
		return c.Default
	}
	return c.Choice == "on"
}

// filtersPanel is what the settings page, or a feed's or source's page,
// shows about filters. A feed's or source's shows the ones that apply to it
// or that it turns on or off itself, each of which it can change there; the
// rest are on its own list of filters. The settings page names the ones on
// by default.
type filtersPanel struct {
	Choices  []filterChoice
	Defaults []filterChoice
	List     string // URL of its list of filters; empty before it's saved
	Settings bool   // the settings page's, which has only defaults
}

// settingsFilters builds the settings page's panel: the filters on by default.
func settingsFilters(filters []store.Filter) filtersPanel {
	p := filtersPanel{List: "/settings/filters", Settings: true}
	for _, fl := range filters {
		if fl.Enabled {
			p.Defaults = append(p.Defaults, choiceOf(fl, nil, nil, ""))
		}
	}
	return p
}

// feedFilters builds a feed's panel. A feed not created yet (ID zero) has no
// list of filters to link to.
func feedFilters(filters []store.Filter, f store.Feed, own store.Choices) filtersPanel {
	var p filtersPanel
	if f.ID != 0 {
		p.List = site.FeedPath(f) + "/filters"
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
		if c := choiceOf(fl, own, above, from); c.Choice != "inherit" || c.Default {
			p.Choices = append(p.Choices, c)
		}
	}
}

// choiceOf pairs a filter with a feed's or source's own choice. above holds
// the level above's choices (the feed's, for a source) or nil, and from
// names it.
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
// saved, or as posted when the page is shown again after a post (a rejected
// save, or a new source's feeds to pick from).
func panelChoices(r *http.Request, posted bool, offered func(store.Choices) filtersPanel, saved store.Choices) filtersPanel {
	p := offered(saved)
	if posted {
		for i := range p.Choices {
			if v := r.FormValue("filter_" + strconv.FormatInt(p.Choices[i].ID, 10)); v != "" {
				p.Choices[i].Choice = v
			}
		}
	}
	return p
}
