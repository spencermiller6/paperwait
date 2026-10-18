package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/opml"
	"myfeed/internal/schedule"
	"myfeed/internal/scheduler"
	"myfeed/internal/store"
)

// The feed form creates a feed (/feeds/new) or edits one (/feeds/{id}/edit):
// name, schedule, time zone and an optional OPML import.

// feedForm is what the "feedform" template needs.
type feedForm struct {
	Editing  bool
	Action   string // where the form posts
	Cancel   string // where "Cancel" goes
	Name     string
	Max      string // stories per source, as entered; empty to use Settings
	Settings store.Settings
	Current  feedRow // the saved feed, when editing
	Schedule scheduleView
	Sources  []sourceEditRow
	NewRow   sourceEditRow // blank row the "Add source" button copies
}

// SourceCount is how many rows hold a source (the blank ones don't).
func (f feedForm) SourceCount() int {
	n := 0
	for _, r := range f.Sources {
		if r.URL != "" && !r.Remove {
			n++
		}
	}
	return n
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
	schedule.Manual:   "Manual",
	schedule.Daily:    "Daily",
	schedule.Weekdays: "Weekdays",
	schedule.Weekly:   "Weekly",
	schedule.Monthly:  "Monthly",
	schedule.Custom:   "Custom",
}

func newScheduleView(f schedule.Form, tz string) scheduleView {
	v := scheduleView{Form: f, Timezone: tz}
	for _, freq := range schedule.Frequencies {
		v.Frequencies = append(v.Frequencies, choice{
			Value:   freq,
			Label:   frequencyLabels[freq],
			Checked: freq == f.Frequency,
			Timed:   freq != schedule.Manual && freq != schedule.Custom,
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
	s.renderFeedForm(w, r, nil, "", nil)
}

func (s *Server) editFeedPage(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	s.renderFeedForm(w, r, &f, "", nil)
}

// renderFeedForm shows the form for a new feed (existing == nil) or an
// existing one. With a problem, the submitted values (including the source
// rows) are shown again alongside it so nothing has to be re-entered.
func (s *Server) renderFeedForm(w http.ResponseWriter, r *http.Request, existing *store.Feed, problem string, rows []sourceEditRow) {
	form := feedForm{Action: "/feeds", Cancel: "/feeds", Sources: rows}
	var sections []store.Section
	if existing != nil {
		var err error
		if sections, err = s.Store.ListSections(r.Context(), existing.ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	if form.Sources == nil {
		form.Sources = []sourceEditRow{blankRow(0)}
		if existing != nil {
			sources, err := s.Store.ListSources(r.Context(), existing.ID)
			if err != nil {
				s.fail(w, err)
				return
			}
			form.Sources = sourceRowsOf(store.BuildOutline(sections, sources))
		}
	}
	settings, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	form.Settings = settings
	// Rows show what they'd inherit: the feed's saved limit, else the global one.
	rowDefault := settings.MaxPerSource
	if existing != nil {
		rowDefault = settings.FeedPerSource(*existing)
	}
	options := sectionOptions(sections)
	for i := range form.Sources {
		form.Sources[i].Sections, form.Sources[i].Default = options, rowDefault
	}
	form.NewRow.Sections, form.NewRow.Default = options, rowDefault
	switch {
	case problem != "":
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
	title := "New feed"
	if existing != nil {
		form.Editing = true
		form.Action, form.Cancel = feedPath(*existing), feedPath(*existing)
		form.Current = feedRowOf(*existing, time.Now())
		title = "Edit " + existing.Name
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "feedform", page{Title: title, Nav: "feeds", Wide: true, Error: problem, Data: form})
}

func (s *Server) createFeed(w http.ResponseWriter, r *http.Request) { s.saveFeed(w, r, nil) }

func (s *Server) updateFeed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	s.saveFeed(w, r, &f)
}

// saveFeed creates a feed (existing == nil) or updates one from the posted
// form, including its sources table and an optional OPML import.
func (s *Server) saveFeed(w http.ResponseWriter, r *http.Request, existing *store.Feed) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		s.renderFeedForm(w, r, existing, "Couldn't read the form: "+err.Error(), nil)
		return
	}
	var saved []store.Source
	var sections []store.Section
	if existing != nil {
		var err error
		if saved, err = s.Store.ListSources(r.Context(), existing.ID); err != nil {
			s.fail(w, err)
			return
		}
		if sections, err = s.Store.ListSections(r.Context(), existing.ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	rows, edits, problems := readSourceRows(r.Form, saved, sections)
	problem := func(msg string) { s.renderFeedForm(w, r, existing, msg, rows) }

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
	if err := scheduler.Validate(cron, tz); err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	maxPerSource, err := parseLimit(r.FormValue("max_per_source"), false)
	if err != nil {
		problem(capitalize(err.Error()) + ".")
		return
	}
	if len(problems) > 0 {
		problem(strings.Join(problems, " "))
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
		s.fail(w, err)
		return
	}
	if err := s.Store.SetFeedMaxPerSource(r.Context(), f.ID, maxPerSource); err != nil {
		s.fail(w, err)
		return
	}
	f.MaxPerSource = maxPerSource
	unfetched, err := s.Store.EditSources(r.Context(), f.ID, edits)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrExists) {
		// Someone changed the sources in another tab; show the form again.
		problem("The sources changed while you were editing. Check the table and save again.")
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}

	notice := "Saved."
	if existing == nil {
		notice = fmt.Sprintf("Created %s.", name)
	}
	if root != nil {
		added, err := opml.Import(r.Context(), s.Store, f, *root)
		if err != nil {
			s.fail(w, err)
			return
		}
		notice += fmt.Sprintf(" Imported %d new sources", added)
		if dup := root.Body.Count() - added; dup > 0 {
			notice += fmt.Sprintf(" (%d already present)", dup)
		}
		notice += "."
	}
	failed, err := s.fetchNew(r, f.ID, unfetched)
	if err != nil {
		s.fail(w, err)
		return
	}
	if failed > 0 {
		notice += fmt.Sprintf(" %d new or changed %s couldn't be fetched; see below.", failed, plural(failed, "source", "sources"))
	}
	redirect(w, r, feedPath(f), notice)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
