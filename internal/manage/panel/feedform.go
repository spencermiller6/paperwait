package panel

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/builder"
	"myfeed/internal/builder/schedule"
	"myfeed/internal/manage/opml"
	"myfeed/internal/reader/site"
	"myfeed/internal/store"
)

// The feed settings form creates a feed (/feeds/new) or changes one
// (/feeds/{id}/settings): its name, stories per source, layout, order,
// schedule and time zone, plus importing sources from OPML. Sources and sections themselves
// are arranged on the feed page.

// feedForm is what the "feedform" template needs.
type feedForm struct {
	Editing      bool
	Action       string // where the form posts
	Cancel       string // where "Cancel" goes
	Name         string
	Max          string   // stories per source, as entered; empty to use Settings
	Layouts      []choice // sections, or grouping by each field, current one checked
	SortSources  []choice // the orders sources can be kept in, current one checked
	SortSections []choice // likewise for sections
	Settings     store.Settings
	Current      feedRow // the saved feed, when editing
	Schedule     scheduleView
	Filters      filtersPanel
	Others       []feedOption // feeds the sources can be copied to, when editing
}

// choice is one radio button or checkbox in the schedule picker.
type choice struct {
	Value   string
	Label   string
	Checked bool
	Timed   bool // frequency that needs a time of day
}

// scheduleView is what the "schedule-fields" template needs.
type scheduleView struct {
	Form        schedule.Form
	Timezone    string
	LocalTZ     bool // let the browser preselect its own zone
	Frequencies []choice
	Weekdays    []choice
	MonthDays   []choice
}

var frequencyLabels = map[string]string{
	schedule.Daily:    "Daily",
	schedule.Weekdays: "Weekdays",
	schedule.Weekly:   "Weekly",
	schedule.Monthly:  "Monthly",
	schedule.Custom:   "Custom",
}

// sortChoices lists the orders to keep things in, with the current one
// checked: as arranged, by name, and by each of fields (nil for sections,
// which have none).
func sortChoices(current store.SortOrder, fields []store.Field) []choice {
	out := []choice{
		{Value: string(store.SortManual), Label: "As arranged", Checked: current == store.SortManual},
		{Value: string(store.SortName), Label: "Name", Checked: current == store.SortName},
	}
	for _, f := range fields {
		o := store.SortByField(f.ID)
		out = append(out, choice{Value: string(o), Label: f.Name + ", then name", Checked: current == o})
	}
	return out
}

// layoutChoices lists the layouts, with the current one checked.
func layoutChoices(current store.Layout, fields []store.Field) []choice {
	out := []choice{{Value: string(store.LayoutSections), Label: "Sections", Checked: current == store.LayoutSections}}
	for _, f := range fields {
		l := store.GroupByField(f.ID)
		out = append(out, choice{Value: string(l), Label: f.Name, Checked: current == l})
	}
	return out
}

// formLayout reads the layout menu.
func formLayout(r *http.Request, fields []store.Field) (store.Layout, error) {
	l := store.Layout(r.FormValue("layout"))
	if l == store.LayoutSections {
		return l, nil
	}
	id, ok := l.FieldID()
	if !ok {
		return "", fmt.Errorf("there's no layout called %q", l)
	}
	if !slices.ContainsFunc(fields, func(f store.Field) bool { return f.ID == id }) {
		return "", errors.New("that field no longer exists; pick another layout")
	}
	return l, nil
}

// formSort reads one of the order menus, which offers fields (nil for
// sections) as well as as arranged and by name.
func formSort(r *http.Request, name string, fields []store.Field) (store.SortOrder, error) {
	o := store.SortOrder(r.FormValue(name))
	if o == store.SortManual || o == store.SortName {
		return o, nil
	}
	if id, ok := o.FieldID(); ok && slices.ContainsFunc(fields, func(f store.Field) bool { return f.ID == id }) {
		return o, nil
	}
	if _, ok := o.FieldID(); ok && fields != nil {
		return "", errors.New("that field no longer exists; pick another order")
	}
	return "", fmt.Errorf("there's no order called %q", o)
}

func newScheduleView(f schedule.Form, tz string) scheduleView {
	v := scheduleView{Form: f, Timezone: tz}
	for _, freq := range schedule.Frequencies {
		v.Frequencies = append(v.Frequencies, choice{
			Value:   freq,
			Label:   frequencyLabels[freq],
			Checked: freq == f.Frequency,
			Timed:   freq != schedule.Custom,
		})
	}
	for _, d := range []int{1, 2, 3, 4, 5, 6, 0} { // Monday first
		v.Weekdays = append(v.Weekdays, choice{Value: strconv.Itoa(d), Label: schedule.DayName(d),
			Checked: slices.Contains(f.Weekdays, d)})
	}
	for d := 1; d <= 31; d++ {
		v.MonthDays = append(v.MonthDays, choice{Value: strconv.Itoa(d), Label: strconv.Itoa(d),
			Checked: slices.Contains(f.MonthDays, d)})
	}
	return v
}

func (s *Server) newFeedPage(w http.ResponseWriter, r *http.Request) {
	s.renderFeedForm(w, r, nil, "")
}

func (s *Server) feedSettingsPage(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	s.renderFeedForm(w, r, &f, "")
}

// renderFeedForm shows the form for a new feed (existing == nil) or an
// existing one. With a problem, the submitted values are shown again
// alongside it so nothing has to be re-entered.
func (s *Server) renderFeedForm(w http.ResponseWriter, r *http.Request, existing *store.Feed, problem string) {
	form := feedForm{Action: "/feeds", Cancel: "/feeds"}
	settings, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	form.Settings = settings
	filters, err := s.Store.ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	var feed store.Feed
	var saved store.Choices
	if existing != nil {
		feed = *existing
		if saved, err = s.Store.FeedChoices(r.Context(), feed.ID); err != nil {
			s.Fail(w, err)
			return
		}
	}
	form.Filters = panelChoices(r, problem, func(c store.Choices) filtersPanel { return feedFilters(filters, feed, c) }, saved)
	sortSources, sortSections, layout := feed.SortSources, feed.SortSections, feed.Layout
	switch {
	case problem != "":
		sortSources, sortSections = store.SortOrder(r.FormValue("sort_sources")), store.SortOrder(r.FormValue("sort_sections"))
		layout = store.Layout(r.FormValue("layout"))
		tz := strings.TrimSpace(r.FormValue("timezone"))
		form.Name = strings.TrimSpace(r.FormValue("name"))
		form.Max = strings.TrimSpace(r.FormValue("max_per_source"))
		form.Schedule = newScheduleView(schedule.FromValues(r.Form), tz)
	case existing != nil:
		form.Name = existing.Name
		if existing.MaxPerSource > 0 {
			form.Max = strconv.Itoa(existing.MaxPerSource)
		}
		form.Schedule = newScheduleView(schedule.FromCron(existing.Schedule), existing.Timezone)
	default:
		form.Schedule = newScheduleView(schedule.FromCron("0 6 * * *"), "UTC")
		form.Schedule.LocalTZ = true
	}
	fields, err := s.Store.ListFields(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	form.Layouts = layoutChoices(layout, fields)
	form.SortSources, form.SortSections = sortChoices(sortSources, fields), sortChoices(sortSections, nil)
	title := "New feed"
	if existing != nil {
		form.Editing = true
		form.Action, form.Cancel = site.FeedPath(*existing), site.FeedPath(*existing)
		form.Current = feedRowOf(*existing, time.Now())
		title = existing.Name + " settings"
		if form.Others, err = s.otherFeeds(r, *existing); err != nil {
			s.Fail(w, err)
			return
		}
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "feedform", site.Page{Title: title, Nav: "feeds", Error: problem, Data: form})
}

func (s *Server) createFeed(w http.ResponseWriter, r *http.Request) { s.saveFeed(w, r, nil) }

func (s *Server) updateFeed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	s.saveFeed(w, r, &f)
}

// saveFeed creates a feed (existing == nil) or updates one from the posted
// form, with an optional OPML import.
func (s *Server) saveFeed(w http.ResponseWriter, r *http.Request, existing *store.Feed) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		s.renderFeedForm(w, r, existing, "Couldn't read the form: "+err.Error())
		return
	}
	problem := func(msg string) { s.renderFeedForm(w, r, existing, msg) }

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		problem("A feed needs a name.")
		return
	}
	cron, err := schedule.FromValues(r.Form).ToCron()
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	tz := strings.TrimSpace(r.FormValue("timezone"))
	if tz == "" {
		tz = "UTC"
	}
	if err := builder.Validate(cron, tz); err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	maxPerSource, err := parseLimit(r.FormValue("max_per_source"), false)
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	fields, err := s.Store.ListFields(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	sortSources, err := formSort(r, "sort_sources", fields)
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	sortSections, err := formSort(r, "sort_sections", nil)
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	layout, err := formLayout(r, fields)
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	// Parse the OPML file before saving anything, so a bad file changes nothing.
	root, err := uploadedOPML(r)
	if err != nil {
		problem(err.Error())
		return
	}

	var f store.Feed
	if existing == nil {
		f, err = s.Store.CreateFeed(r.Context(), name, cron, tz)
	} else {
		f = *existing
		err = s.Store.UpdateFeed(r.Context(), f.ID, name, cron, tz)
	}
	if errors.Is(err, store.ErrExists) {
		problem(fmt.Sprintf("There's already a feed called %q.", name))
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	if err := s.Store.SetFeedMaxPerSource(r.Context(), f.ID, maxPerSource); err != nil {
		s.Fail(w, err)
		return
	}
	f.MaxPerSource = maxPerSource
	if err := s.Store.SetFeedSort(r.Context(), f.ID, sortSources, sortSections); err != nil {
		s.Fail(w, err)
		return
	}
	if err := s.Store.SetFeedLayout(r.Context(), f.ID, layout); err != nil {
		s.Fail(w, err)
		return
	}
	filters, err := s.Store.ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	saved, err := s.Store.FeedChoices(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	if err := s.Store.SetFeedChoices(r.Context(), f.ID, readChoices(r, filters, saved)); err != nil {
		s.Fail(w, err)
		return
	}

	notice := "Saved."
	if existing == nil {
		notice = fmt.Sprintf("Created %s.", name)
	}
	if root != nil {
		before, err := s.Store.ListAllSources(r.Context())
		if err != nil {
			s.Fail(w, err)
			return
		}
		added, err := opml.Import(r.Context(), s.Store, f, *root)
		if err != nil {
			s.Fail(w, err)
			return
		}
		s.fetchAdded(r, before)
		notice += fmt.Sprintf(" Imported %d new sources", added)
		if dup := root.Body.Count() - added; dup > 0 {
			notice += fmt.Sprintf(" (%d already present)", dup)
		}
		notice += "."
	}
	site.Redirect(w, r, site.FeedPath(f), notice)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
