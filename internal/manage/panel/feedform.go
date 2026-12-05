package panel

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/builder"
	"paperwait/internal/builder/schedule"
	"paperwait/internal/manage/opml"
	"paperwait/internal/reader"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// The feed settings form creates a feed (/feeds/new) or changes one
// (/feeds/{id}/settings): its name, order, schedule and time zone, how
// it's delivered, plus importing sources from OPML. Sources and sections themselves are arranged
// on the feed page.

// feedForm is what the "feedform" template needs.
type feedForm struct {
	Editing      bool
	Action       string // where the form posts
	Cancel       string // where "Cancel" goes
	Name         string
	SortSources  []choice // the orders sources can be kept in, current one checked
	SortSections []choice // likewise for sections
	Settings     store.Settings
	Current      feedRow // the saved feed, when editing
	Schedule     scheduleView
	Delivery     []choice // the modes it can be delivered by, current one checked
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
// checked.
func sortChoices(current store.SortOrder) []choice {
	return []choice{
		{Value: string(store.SortManual), Label: "As arranged", Checked: current == store.SortManual},
		{Value: string(store.SortName), Label: "Name", Checked: current == store.SortName},
	}
}

// deliveryChoices lists the modes a feed can be delivered by, with the
// current one checked.
func deliveryChoices(current string) []choice {
	var out []choice
	for _, c := range deliver.Choices {
		out = append(out, choice{Value: c.Mode, Label: c.Label, Checked: c.Mode == current})
	}
	return out
}

// formSort reads one of the order menus.
func formSort(r *http.Request, name string) (store.SortOrder, error) {
	if o := store.SortOrder(r.FormValue(name)); o.Valid() {
		return o, nil
	}
	return "", fmt.Errorf("there's no order called %q", r.FormValue(name))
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
	settings, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	form.Settings = settings
	filters, err := s.Store(r).ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	var feed store.Feed
	var saved store.Choices
	if existing != nil {
		feed = *existing
		if saved, err = s.Store(r).FeedChoices(r.Context(), feed.ID); err != nil {
			s.Fail(w, err)
			return
		}
	}
	form.Filters = panelChoices(r, problem != "", func(c store.Choices) filtersPanel { return feedFilters(filters, feed, c) }, saved)
	sortSources, sortSections := feed.SortSources, feed.SortSections
	delivery := deliver.Web
	if existing != nil {
		if delivery, err = deliver.ModeOf(r.Context(), s.Store(r), feed.ID); err != nil {
			s.Fail(w, err)
			return
		}
	}
	switch {
	case problem != "":
		sortSources, sortSections = store.SortOrder(r.FormValue("sort_sources")), store.SortOrder(r.FormValue("sort_sections"))
		delivery = r.FormValue("delivery")
		tz := strings.TrimSpace(r.FormValue("timezone"))
		form.Name = strings.TrimSpace(r.FormValue("name"))
		form.Schedule = newScheduleView(schedule.FromValues(r.Form), tz)
	case existing != nil:
		form.Name = existing.Name
		form.Schedule = newScheduleView(schedule.FromCron(existing.Schedule), existing.Timezone)
	default:
		form.Schedule = newScheduleView(schedule.FromCron("0 6 * * *"), "UTC")
		form.Schedule.LocalTZ = true
	}
	form.SortSources, form.SortSections = sortChoices(sortSources), sortChoices(sortSections)
	form.Delivery = deliveryChoices(delivery)
	title := "New feed"
	parent := feedsParent
	if existing != nil {
		parent = feedParent(*existing)
		form.Editing = true
		form.Action, form.Cancel = site.FeedPath(*existing), site.FeedPath(*existing)
		form.Current = feedRowOf(reader.DatesOf(settings), *existing, time.Now())
		title = existing.Name + " settings"
		if form.Others, err = s.otherFeeds(r, *existing); err != nil {
			s.Fail(w, err)
			return
		}
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "feedform", site.Page{Title: title, Nav: "feeds", Error: problem, Data: form, Parent: parent})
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
	if err := builder.CheckFeedName(name); err != nil {
		problem(capitalize(err.Error()) + ".")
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
	sortSources, err := formSort(r, "sort_sources")
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	sortSections, err := formSort(r, "sort_sections")
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	delivery := cmp.Or(r.FormValue("delivery"), deliver.Web)
	if !deliver.Valid(delivery) {
		problem(fmt.Sprintf("There's no delivery mode called %q.", delivery))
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
		f, err = s.Store(r).CreateFeed(r.Context(), name, cron, tz)
	} else {
		f = *existing
		err = s.Store(r).UpdateFeed(r.Context(), f.ID, name, cron, tz)
	}
	if errors.Is(err, store.ErrExists) {
		problem(fmt.Sprintf("There's already a feed called %q.", name))
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	if err := s.Store(r).SetFeedSort(r.Context(), f.ID, sortSources, sortSections); err != nil {
		s.Fail(w, err)
		return
	}
	if err := deliver.SetMode(r.Context(), s.Store(r), f.ID, delivery); err != nil {
		s.Fail(w, err)
		return
	}
	filters, err := s.Store(r).ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	saved, err := s.Store(r).FeedChoices(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	if err := s.Store(r).SetFeedChoices(r.Context(), f.ID, readChoices(r, filters, saved)); err != nil {
		s.Fail(w, err)
		return
	}

	notice := "Saved."
	if existing == nil {
		notice = fmt.Sprintf("Created %s.", name)
	}
	if root != nil {
		before, err := s.Store(r).ListAllSources(r.Context())
		if err != nil {
			s.Fail(w, err)
			return
		}
		added, err := opml.Import(r.Context(), s.Store(r), f, *root)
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
	// Saving stays on the settings; a new feed opens on its own page.
	next := site.FeedPath(f) + "/settings"
	if existing == nil {
		next = site.FeedPath(f)
	}
	site.Redirect(w, r, next, notice)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
