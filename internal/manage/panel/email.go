package panel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"myfeed/internal/reader/site"
	"myfeed/internal/store"
)

// The email source page adds a source that receives mail
// (/feeds/{id}/sources/new-email), or edits one: its name, section, stories
// per edition. The builder makes it, with its own email address (see
// builder.NewEmailSource), which the page shows, to subscribe with or
// forward mail to.

// emailForm is what the "email" template needs.
type emailForm struct {
	Feed       store.Feed
	FeedPath   string
	Action     string
	New        bool
	Makes      bool // whether myfeed is set up to make email sources
	Title      string
	SectionID  int64
	Sections   []sectionOption
	Max        string
	PerSection int
	Address    string // empty for a new source
	Filters    filtersPanel
}

// Name is how the page refers to the source.
func (f emailForm) Name() string { return f.Title }

func (s *Server) newEmailPage(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	// The add page names it after the page it was given.
	q := r.URL.Query()
	section, _ := strconv.ParseInt(q.Get("section"), 10, 64)
	s.renderEmailForm(w, r, f, nil, emailForm{SectionID: section, Title: q.Get("title")}, "")
}

func (s *Server) emailPage(w http.ResponseWriter, r *http.Request, f store.Feed, src store.Source) {
	s.renderEmailForm(w, r, f, &src, emailForm{Title: src.Title, SectionID: src.SectionID, Max: limitText(src.MaxPerSource)}, "")
}

// renderEmailForm shows the form for a new email source (src == nil) or an
// existing one, with entered values and, after a rejected save, the problem.
func (s *Server) renderEmailForm(w http.ResponseWriter, r *http.Request, f store.Feed, src *store.Source, form emailForm, problem string) {
	sections, err := s.Store(r).ListSections(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	settings, err := s.Store(r).GetSettings(r.Context())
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
	form.Filters = panelChoices(r, r.Method == http.MethodPost, func(c store.Choices) filtersPanel {
		return sourceFilters(filters, f, source, feedChoices, c)
	}, saved)
	form.Feed, form.FeedPath = f, site.FeedPath(f)
	form.Sections = sectionOptions(sections)
	form.PerSection = settings.MaxPerSection
	form.New = src == nil
	form.Makes = s.Builder.MakesEmailSources()
	form.Action = site.FeedPath(f) + "/sources/email"
	title := "Add an email source"
	if src != nil {
		form.Action = sourcePath(f, src.ID)
		form.Address = s.Builder.EmailAddress(src.URL)
		title = src.DisplayName()
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "email", site.Page{Title: title, Nav: "feeds", Error: problem, Data: form,
		Trail: trail(feedTrail(f), title)})
}

// readEmailForm reads the posted fields, returning them as entered (to show
// again if anything is wrong), the source to save without its URL, and any
// problem.
func readEmailForm(r *http.Request) (form emailForm, fields store.SourceFields, problem string) {
	form = emailForm{
		Title: strings.TrimSpace(r.FormValue("title")),
		Max:   strings.TrimSpace(r.FormValue("max_per_source")),
	}
	form.SectionID, _ = strconv.ParseInt(r.FormValue("section"), 10, 64)
	fields = store.SourceFields{Title: form.Title, SectionID: form.SectionID}
	var err error
	fields.MaxPerSource, err = parseLimit(form.Max, "stories per edition")
	switch {
	case form.Title == "":
		return form, fields, "An email source needs a name, such as Newsletters."
	case err != nil:
		return form, fields, capitalize(err.Error()) + "."
	}
	return form, fields, ""
}

func (s *Server) createEmailSource(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	form, fields, problem := readEmailForm(r)
	if problem != "" {
		s.renderEmailForm(w, r, f, nil, form, problem)
		return
	}
	url, err := s.Builder.NewEmailSource(r.Context(), form.Title)
	if err != nil {
		s.renderEmailForm(w, r, f, nil, form, capitalize(err.Error())+". See Email sources in the README.")
		return
	}
	fields.URL = url
	_, err = s.Store(r).AddSource(r.Context(), f.ID, fields)
	if err != nil {
		// Don't leave behind an address nothing reads.
		s.Builder.DeleteEmailSource(r.Context(), url)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderEmailForm(w, r, f, nil, form, "That section no longer exists. Pick another one.")
		return
	case err != nil:
		s.Fail(w, err)
		return
	}
	src, err := s.sourceByURL(r, f, url)
	if err == nil {
		err = s.saveSourceChoices(r, f, src)
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, sourcePath(f, src.ID)+"#address", fmt.Sprintf("Added %s. Subscribe with its address, or forward mail to it.", src.DisplayName()))
}

func (s *Server) updateEmailSource(w http.ResponseWriter, r *http.Request, f store.Feed, src store.Source) {
	form, fields, problem := readEmailForm(r)
	if problem != "" {
		s.renderEmailForm(w, r, f, &src, form, problem)
		return
	}
	fields.URL = src.URL
	_, err := s.Store(r).EditSources(r.Context(), f.ID, []store.SourceEdit{{ID: src.ID, SourceFields: fields}})
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.renderEmailForm(w, r, f, &src, form, "That section no longer exists. Pick another one.")
		return
	case err != nil:
		s.Fail(w, err)
		return
	}
	if err := s.saveSourceChoices(r, f, src); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, sourcePath(f, src.ID)+"#address", fmt.Sprintf("Saved %s.", fields.Title))
}
