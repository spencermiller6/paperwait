package panel

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/manage/opml"
	"myfeed/internal/reader/site"
	"myfeed/internal/store"
	"myfeed/internal/textutil"
)

// The source page adds one source to a feed (/feeds/{id}/sources/new) or
// edits one (/feeds/{id}/sources/{sid}): its name, address, website,
// section, stories per edition and fields, where a new field can be added
// too. Arranging sources happens on the feed page.

// sourceForm is what the "source" template needs.
type sourceForm struct {
	Feed      store.Feed
	FeedPath  string
	Action    string
	New       bool
	Title     string           // as entered; empty uses FeedTitle
	FeedTitle string           // what the source calls itself
	Values    map[int64]string // field values as entered, by field ID
	Fields    []fieldInput     // a box for each field
	NewField  string           // the name of a field to add, as entered
	NewValue  string           // the source's value for it
	URL       string
	SiteURL   string
	SectionID int64
	Sections  []sectionOption
	Max       string // stories per edition as entered; empty uses Inherit
	Inherit   int    // what the feed gives sources without their own
	LastFetch string // empty if never fetched
	Failed    string // the last fetch's error
	Filters   filtersPanel
}

// Name is how the page refers to the source.
func (f sourceForm) Name() string {
	switch {
	case f.Title != "":
		return f.Title
	case f.FeedTitle != "":
		return f.FeedTitle
	}
	return f.URL
}

// fieldInput is one field's box on the source form.
type fieldInput struct {
	ID          int64
	Name        string
	Value       string
	Placeholder string // what the feed reports for it, if anything
}

// sectionOption is a section offered in a dropdown, labelled with its path.
type sectionOption struct {
	ID    int64
	Label string // "Tech / Go"
}

// sectionOptions lists a feed's sections in outline order.
func sectionOptions(sections []store.Section) []sectionOption {
	paths := store.SectionPaths(sections)
	var out []sectionOption
	store.BuildOutline(sections, nil).Walk(func(n *store.Outline, _ int) {
		out = append(out, sectionOption{ID: n.Section.ID, Label: strings.Join(paths[n.Section.ID], " / ")})
	})
	return out
}

// sourceFromPath loads the {sid} source of the {id} feed, writing a 404 and
// returning false if there isn't one.
func (s *Server) sourceFromPath(w http.ResponseWriter, r *http.Request) (store.Feed, store.Source, bool) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return f, store.Source{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("sid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return f, store.Source{}, false
	}
	sources, err := s.Store.ListSources(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return f, store.Source{}, false
	}
	for _, src := range sources {
		if src.ID == id {
			return f, src, true
		}
	}
	http.NotFound(w, r)
	return f, store.Source{}, false
}

func (s *Server) newSourcePage(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	// "+ Source" in a section on the feed page picks that section.
	section, _ := strconv.ParseInt(r.URL.Query().Get("section"), 10, 64)
	s.renderSourceForm(w, r, f, nil, sourceForm{SectionID: section}, "")
}

func (s *Server) sourcePage(w http.ResponseWriter, r *http.Request) {
	f, src, ok := s.sourceFromPath(w, r)
	if !ok {
		return
	}
	s.renderSourceForm(w, r, f, &src, sourceForm{Title: src.Title, Values: src.Values, URL: src.URL, SiteURL: src.SiteURL,
		SectionID: src.SectionID, Max: limitText(src.MaxPerSource)}, "")
}

// renderSourceForm shows the form for a new source (src == nil) or an
// existing one, with entered values and, after a rejected save, the problem.
func (s *Server) renderSourceForm(w http.ResponseWriter, r *http.Request, f store.Feed, src *store.Source, form sourceForm, problem string) {
	sections, err := s.Store.ListSections(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	settings, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	filters, feedChoices, saved, err := s.sourceChoices(r, f, src)
	if err != nil {
		s.Fail(w, err)
		return
	}
	var source store.Source
	if src != nil {
		source = *src
	}
	form.Filters = panelChoices(r, problem, func(c store.Choices) filtersPanel {
		return sourceFilters(filters, f, source, feedChoices, c)
	}, saved)
	fields, err := s.Store.ListFields(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	// What the feed reports, without the source's own values.
	reported := store.Source{FeedAuthor: source.FeedAuthor}
	for _, fl := range fields {
		form.Fields = append(form.Fields, fieldInput{ID: fl.ID, Name: fl.Name, Value: form.Values[fl.ID],
			Placeholder: reported.Value(fl)})
	}
	form.Feed, form.FeedPath = f, site.FeedPath(f)
	form.Sections = sectionOptions(sections)
	form.Inherit = settings.FeedPerSource(f)
	form.New = src == nil
	form.Action = site.FeedPath(f) + "/sources"
	title := "Add a source"
	if src != nil {
		form.Action = sourcePath(f, src.ID)
		form.FeedTitle, form.Failed = src.FeedTitle, src.LastError
		if !src.LastFetchedAt.IsZero() {
			form.LastFetch = src.LastFetchedAt.In(site.Location(f.Timezone)).Format("Jan 2, 15:04")
		}
		title = form.Name()
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "source", site.Page{Title: title, Nav: "feeds", Error: problem, Data: form})
}

func sourcePath(f store.Feed, id int64) string {
	return site.FeedPath(f) + "/sources/" + strconv.FormatInt(id, 10)
}

// readSourceForm reads the posted fields, returning them as entered (to show
// again if anything is wrong), the source to save and any problem.
func readSourceForm(r *http.Request) (sourceForm, store.SourceFields, string) {
	form := sourceForm{
		Title:    strings.TrimSpace(r.FormValue("title")),
		Values:   map[int64]string{},
		NewField: strings.TrimSpace(r.FormValue("new_field")),
		NewValue: strings.TrimSpace(r.FormValue("new_value")),
		URL:      strings.TrimSpace(r.FormValue("url")),
		SiteURL:  strings.TrimSpace(r.FormValue("site")),
		Max:      strings.TrimSpace(r.FormValue("max_per_source")),
	}
	form.SectionID, _ = strconv.ParseInt(r.FormValue("section"), 10, 64)
	for key, vs := range r.PostForm {
		if raw, ok := strings.CutPrefix(key, "field-"); ok && len(vs) > 0 {
			if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
				form.Values[id] = strings.TrimSpace(vs[0])
			}
		}
	}
	fields := store.SourceFields{URL: form.URL, Title: form.Title, Values: form.Values, SiteURL: form.SiteURL, SectionID: form.SectionID}
	var err error
	switch fields.MaxPerSource, err = parseLimit(form.Max, false); {
	case form.URL == "":
		return form, fields, "A source needs a feed URL."
	case !isWebURL(form.URL):
		return form, fields, fmt.Sprintf("%q isn't a web address. It should start with http:// or https://.", form.URL)
	case form.SiteURL != "" && !isWebURL(form.SiteURL):
		return form, fields, fmt.Sprintf("The website %q should start with http:// or https://.", form.SiteURL)
	case err != nil:
		return form, fields, capitalize(err.Error()) + "."
	case form.NewValue != "" && form.NewField == "":
		return form, fields, "Give the new field a name."
	}
	return form, fields, ""
}

// addNewField adds the field named on the form, if there is one and it
// doesn't exist yet, and gives the source the value entered for it. Either
// way, it then shows as the field's own box.
func (s *Server) addNewField(r *http.Request, form *sourceForm) error {
	if form.NewField == "" {
		return nil
	}
	fl, err := s.Store.EnsureField(r.Context(), form.NewField)
	if err != nil {
		return err
	}
	if form.NewValue != "" {
		form.Values[fl.ID] = form.NewValue
	}
	form.NewField, form.NewValue = "", ""
	return nil
}

func (s *Server) createSource(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	form, fields, problem := readSourceForm(r)
	if problem != "" {
		s.renderSourceForm(w, r, f, nil, form, problem)
		return
	}
	if err := s.addNewField(r, &form); err != nil {
		s.Fail(w, err)
		return
	}
	added, err := s.Store.AddSource(r.Context(), f.ID, fields)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderSourceForm(w, r, f, nil, form, "That section no longer exists. Pick another one.")
		return
	case err != nil:
		s.Fail(w, err)
		return
	case !added:
		s.renderSourceForm(w, r, f, nil, form, "That source is already in this feed.")
		return
	}
	src, err := s.sourceByURL(r, f, fields.URL)
	if err == nil {
		err = s.saveSourceChoices(r, f, src)
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.fetchAndReturn(w, r, f, src, "Added")
}

func (s *Server) updateSource(w http.ResponseWriter, r *http.Request) {
	f, src, ok := s.sourceFromPath(w, r)
	if !ok {
		return
	}
	form, fields, problem := readSourceForm(r)
	if problem != "" {
		s.renderSourceForm(w, r, f, &src, form, problem)
		return
	}
	if err := s.addNewField(r, &form); err != nil {
		s.Fail(w, err)
		return
	}
	unfetched, err := s.Store.EditSources(r.Context(), f.ID, []store.SourceEdit{{ID: src.ID, SourceFields: fields}})
	switch {
	case errors.Is(err, store.ErrExists):
		s.renderSourceForm(w, r, f, &src, form, "Another source in this feed already has that feed URL.")
		return
	case errors.Is(err, store.ErrNotFound):
		s.renderSourceForm(w, r, f, &src, form, "That section no longer exists. Pick another one.")
		return
	case err != nil:
		s.Fail(w, err)
		return
	}
	if src, err = s.sourceByURL(r, f, fields.URL); err == nil {
		err = s.saveSourceChoices(r, f, src)
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	if len(unfetched) == 0 {
		site.Redirect(w, r, sourceAnchor(f, src.ID), fmt.Sprintf("Saved %s.", src.DisplayName()))
		return
	}
	// A new feed URL is checked straight away, like a new source.
	s.fetchAndReturn(w, r, f, src, "Saved")
}

func (s *Server) deleteSource(w http.ResponseWriter, r *http.Request) {
	f, src, ok := s.sourceFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store.RemoveSource(r.Context(), f.ID, src.URL); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, site.FeedPath(f), fmt.Sprintf("Deleted %s.", src.DisplayName()))
}

// sourceChoices returns the filters, the feed's filter choices and the
// source's own (none for a source not added yet).
func (s *Server) sourceChoices(r *http.Request, f store.Feed, src *store.Source) ([]store.Filter, store.Choices, store.Choices, error) {
	filters, err := s.Store.ListFilters(r.Context())
	if err != nil {
		return nil, nil, nil, err
	}
	feedChoices, err := s.Store.FeedChoices(r.Context(), f.ID)
	if err != nil || src == nil {
		return filters, feedChoices, nil, err
	}
	bySource, err := s.Store.SourceChoices(r.Context(), f.ID)
	return filters, feedChoices, bySource[src.ID], err
}

// saveSourceChoices saves the filter choices posted with a source's form.
func (s *Server) saveSourceChoices(r *http.Request, f store.Feed, src store.Source) error {
	filters, _, saved, err := s.sourceChoices(r, f, &src)
	if err != nil {
		return err
	}
	return s.Store.SetSourceChoices(r.Context(), src.ID, readChoices(r, filters, saved))
}

func (s *Server) sourceByURL(r *http.Request, f store.Feed, url string) (store.Source, error) {
	sources, err := s.Store.ListSources(r.Context(), f.ID)
	if err != nil {
		return store.Source{}, err
	}
	for _, src := range sources {
		if src.URL == url {
			return src, nil
		}
	}
	return store.Source{}, fmt.Errorf("source %q: %w", url, store.ErrNotFound)
}

// fetchAndReturn fetches a new or readdressed source, so a wrong URL shows up
// now rather than at publish time, then goes back to it on the feed page.
func (s *Server) fetchAndReturn(w http.ResponseWriter, r *http.Request, f store.Feed, src store.Source, done string) {
	stats, err := s.Builder.Refresh(r.Context(), []store.Source{src})
	if err != nil {
		s.Fail(w, err)
		return
	}
	src, err = s.sourceByURL(r, f, src.URL)
	if err != nil {
		s.Fail(w, err)
		return
	}
	if stats.Failed > 0 {
		site.RedirectErr(w, r, sourceAnchor(f, src.ID), fmt.Sprintf("%s %s, but fetching it failed: %s", done, src.DisplayName(), src.LastError))
		return
	}
	site.Redirect(w, r, sourceAnchor(f, src.ID), fmt.Sprintf("%s %s (%d new %s).", done, src.DisplayName(),
		stats.NewItems, plural(stats.NewItems, "story", "stories")))
}

func sourceAnchor(f store.Feed, id int64) string {
	return site.FeedPath(f) + "#source-" + strconv.FormatInt(id, 10)
}

// limitText shows a stories-per-source limit in a field, empty for inherit.
func limitText(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// downloadOPML sends the feed's sources as an OPML file.
func (s *Server) downloadOPML(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	sources, err := s.Store.ListSources(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	sections, err := s.Store.ListSections(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	fields, err := s.Store.ListFields(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	var buf bytes.Buffer
	if err := opml.Write(&buf, opml.FromFeed(f, store.BuildOutline(sections, sources), fields), time.Now()); err != nil {
		s.Fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.opml"`, textutil.Slug(f.Name)))
	w.Write(buf.Bytes())
}
