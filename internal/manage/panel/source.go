package panel

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/builder"
	"paperwait/internal/builder/discover"
	"paperwait/internal/manage/opml"
	"paperwait/internal/reader"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
	"paperwait/internal/textutil"
)

// The source page adds one source to a feed (/feeds/{id}/sources/new) or
// edits one (/feeds/{id}/sources/{sid}): its name, address, website,
// section and stories per edition. Arranging sources happens on the feed
// page.

// sourceForm is what the "source" template needs.
type sourceForm struct {
	Feed       store.Feed
	FeedPath   string
	Action     string
	New        bool
	Title      string // as entered; filled from FeedTitle when saved empty
	FeedTitle  string // what the source calls itself
	URL        string
	SiteURL    string
	SectionID  int64
	Sections   []sectionOption
	Max        string // stories per edition as entered; empty for no cap of its own
	LastFetch  string // empty if never fetched
	Failed     string // the last fetch's error
	Filters    filtersPanel
	Found      []discover.Feed // the feeds "Find feed" found, when there are several to pick from
	FindNote   string          // what "Find feed" did to the address
	FindError  string          // why "Find feed" couldn't find one
	FoundTitle string          // the title of the feed "Find feed" or "Use" put in place, the name's hint until it's saved
}

// NameHint is the hint in the name's box: the name a source saved without
// one takes.
func (f sourceForm) NameHint() string {
	return cmp.Or(f.FoundTitle, f.FeedTitle, "The feed's own title")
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

// sectionOption is a section offered in a dropdown.
type sectionOption struct {
	ID    int64
	Label string
}

// sectionOptions lists a feed's sections, in order.
func sectionOptions(sections []store.Section) []sectionOption {
	var out []sectionOption
	for _, sec := range sections {
		out = append(out, sectionOption{ID: sec.ID, Label: sec.Name})
	}
	return out
}

// sourceFromPath loads the {sid} source of the {id} feed, writing a 404 and
// returning false if there isn't one.
func (s *Server) sourceFromPath(w http.ResponseWriter, r *http.Request) (store.Feed, store.Source, bool) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return f, store.Source{}, false
	}
	src, ok := s.sourceFromPathIn(w, r, f)
	return f, src, ok
}

// sourceFromPathIn is sourceFromPath with its feed already loaded.
func (s *Server) sourceFromPathIn(w http.ResponseWriter, r *http.Request, f store.Feed) (store.Source, bool) {
	id, err := strconv.ParseInt(r.PathValue("sid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Source{}, false
	}
	src, err := s.Store(r).SourceIn(r.Context(), f.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return store.Source{}, false
	} else if err != nil {
		s.Fail(w, err)
		return store.Source{}, false
	}
	return src, true
}

func (s *Server) newSourcePage(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	// "+ Source" in a section on the feed page picks that section, and the
	// add page passes on the address it was given.
	q := r.URL.Query()
	section, _ := strconv.ParseInt(q.Get("section"), 10, 64)
	s.renderSourceForm(w, r, f, nil, sourceForm{SectionID: section, URL: q.Get("url")}, "")
}

func (s *Server) sourcePage(w http.ResponseWriter, r *http.Request) {
	f, src, ok := s.sourceFromPath(w, r)
	if !ok {
		return
	}
	if s.isEmail(src) {
		s.emailPage(w, r, f, src)
		return
	}
	s.renderSourceForm(w, r, f, &src, sourceForm{Title: src.Title, URL: src.URL, SiteURL: src.SiteURL,
		SectionID: src.SectionID, Max: limitText(src.MaxPerSource)}, "")
}

// renderSourceForm shows the form for a new source (src == nil) or an
// existing one, with entered values and, after a rejected save, the problem.
func (s *Server) renderSourceForm(w http.ResponseWriter, r *http.Request, f store.Feed, src *store.Source, form sourceForm, problem string) {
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
	// A form shown again after a post keeps the filter choices it posted.
	form.Filters = panelChoices(r, r.Method == http.MethodPost, func(c store.Choices) filtersPanel {
		return sourceFilters(filters, f, source, feedChoices, c)
	}, saved)
	form.Feed, form.FeedPath = f, site.FeedPath(f)
	form.Sections = sectionOptions(sections)
	form.New = src == nil
	form.Action = site.FeedPath(f) + "/sources"
	title := "Add a source"
	if src != nil {
		form.Action = sourcePath(f, src.ID)
		form.FeedTitle, form.Failed = src.FeedTitle, src.LastError
		if !src.LastFetchedAt.IsZero() {
			form.LastFetch = reader.DatesOf(settings).DateTime(src.LastFetchedAt)
		}
		title = form.Name()
	}
	if problem != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	s.render(w, r, "source", site.Page{Title: title, Nav: "feeds", Error: problem, Data: form,
		Parent: feedParent(f)})
}

func sourcePath(f store.Feed, id int64) string {
	return site.FeedPath(f) + "/sources/" + strconv.FormatInt(id, 10)
}

// readSourceForm reads the posted fields, returning them as entered (to show
// again if anything is wrong), the source to save and any problem.
func readSourceForm(r *http.Request) (sourceForm, store.SourceFields, string) {
	form := sourceForm{
		Title:   strings.TrimSpace(r.FormValue("title")),
		URL:     strings.TrimSpace(r.FormValue("url")),
		SiteURL: strings.TrimSpace(r.FormValue("site")),
		Max:     strings.TrimSpace(r.FormValue("max_per_source")),
	}
	form.SectionID, _ = strconv.ParseInt(r.FormValue("section"), 10, 64)
	fields := store.SourceFields{URL: form.URL, Title: form.Title, SiteURL: form.SiteURL, SectionID: form.SectionID}
	var err error
	if err = builder.CheckSource(fields); err == nil {
		fields.MaxPerSource, err = parseLimit(form.Max, "stories per edition")
	}
	if err != nil {
		return form, fields, capitalize(err.Error()) + "."
	}
	return form, fields, ""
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
	src, stats, added, err := s.Builder.AddSource(r.Context(), s.Store(r), f.ID, fields)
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
	if err := s.saveSourceChoices(r, f, src); err == nil {
		err = s.Store(r).NameFromFeed(r.Context(), src.ID)
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.reportFetch(w, r, f, src, stats, "Added")
}

// findFeed is the form's "Find feed" button: it shows the form again with the
// feed the address leads to in place of it, or the feeds to pick from if
// there are several. Their Use buttons put one in place. Nothing is saved.
func (s *Server) findFeed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	var src *store.Source
	if r.PathValue("sid") != "" {
		found, ok := s.sourceFromPathIn(w, r, f)
		if !ok {
			return
		}
		src = &found
	}
	form, _, _ := readSourceForm(r)
	if use := r.FormValue("use"); use != "" {
		form.URL = use
		// The picklist posts each feed's address and title beside its "Use".
		if i := slices.Index(r.Form["found-url"], use); i >= 0 && i < len(r.Form["found-title"]) {
			form.FoundTitle = r.Form["found-title"][i]
		}
		s.renderSourceForm(w, r, f, src, form, "")
		return
	}
	// Problems show beside the address, the part of the page "Find feed" fills in.
	switch {
	case form.URL == "":
		form.FindError = "Enter a website, channel or feed to find a feed at."
		s.renderSourceForm(w, r, f, src, form, "")
		return
	case !builder.IsWebURL(form.URL):
		form.FindError = fmt.Sprintf("%q isn't a web address. It should start with http:// or https://.", form.URL)
		s.renderSourceForm(w, r, f, src, form, "")
		return
	}
	found, err := s.Builder.Discover(r.Context(), form.URL)
	switch {
	case errors.Is(err, discover.ErrNoFeed):
		form.FindError = fmt.Sprintf("Couldn't find a feed at %s.", form.URL)
	case err != nil:
		form.FindError = fmt.Sprintf("Couldn't load %s: %v", form.URL, err)
	case len(found) > 1:
		form.Found = found
	case found[0].URL == form.URL:
		form.FindNote = "That's already a feed."
		form.FoundTitle = found[0].Title
	default:
		form.URL, form.FoundTitle = found[0].URL, found[0].Title
		form.FindNote = "Found " + cmp.Or(found[0].Title, "a feed") + "."
	}
	s.renderSourceForm(w, r, f, src, form, "")
}

func (s *Server) updateSource(w http.ResponseWriter, r *http.Request) {
	f, src, ok := s.sourceFromPath(w, r)
	if !ok {
		return
	}
	if s.isEmail(src) {
		s.updateEmailSource(w, r, f, src)
		return
	}
	form, fields, problem := readSourceForm(r)
	if problem != "" {
		s.renderSourceForm(w, r, f, &src, form, problem)
		return
	}
	unfetched, err := s.Store(r).EditSources(r.Context(), f.ID, []store.SourceEdit{{ID: src.ID, SourceFields: fields}})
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
		if err := s.Store(r).NameFromFeed(r.Context(), src.ID); err != nil {
			s.Fail(w, err)
			return
		}
		site.Redirect(w, r, sourcePath(f, src.ID), fmt.Sprintf("Saved %s.", noticeName(src)))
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
	leftover, err := s.Builder.RemoveSource(r.Context(), f.ID, src.URL)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.Fail(w, err)
		return
	}
	back := site.FeedPath(f)
	if r.FormValue("back") == "failing" {
		back = "/feeds/failing"
	}
	msg := fmt.Sprintf("Deleted %s.", noticeName(src))
	if leftover != "" {
		msg = fmt.Sprintf("Deleted %s, but its address may still take mail: delete it at %s.", noticeName(src), leftover)
	}
	site.Redirect(w, r, back, msg)
}

// isEmail reports whether src is an email source (see builder.NewEmailSource).
func (s *Server) isEmail(src store.Source) bool { return s.Builder.EmailAddress(src.URL) != "" }

// sourceChoices returns the filters, the feed's filter choices and the
// source's own (none for a source not added yet).
func (s *Server) sourceChoices(r *http.Request, f store.Feed, src *store.Source) ([]store.Filter, store.Choices, store.Choices, error) {
	filters, err := s.Store(r).ListFilters(r.Context())
	if err != nil {
		return nil, nil, nil, err
	}
	feedChoices, err := s.Store(r).FeedChoices(r.Context(), f.ID)
	if err != nil || src == nil {
		return filters, feedChoices, nil, err
	}
	bySource, err := s.Store(r).SourceChoices(r.Context(), f.ID)
	return filters, feedChoices, bySource[src.ID], err
}

// saveSourceChoices saves the filter choices posted with a source's form.
func (s *Server) saveSourceChoices(r *http.Request, f store.Feed, src store.Source) error {
	filters, _, saved, err := s.sourceChoices(r, f, &src)
	if err != nil {
		return err
	}
	return s.Store(r).SetSourceChoices(r.Context(), src.ID, readChoices(r, filters, saved))
}

func (s *Server) sourceByURL(r *http.Request, f store.Feed, url string) (store.Source, error) {
	sources, err := s.Store(r).ListSources(r.Context(), f.ID)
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

// fetchAndReturn fetches a readdressed source, so a wrong URL shows up now
// rather than at publish time, names it from its feed if it has no name,
// then shows its page with how that went.
func (s *Server) fetchAndReturn(w http.ResponseWriter, r *http.Request, f store.Feed, src store.Source, done string) {
	stats, err := s.Builder.Refresh(r.Context(), []store.Source{src})
	if err == nil {
		err = s.Store(r).NameFromFeed(r.Context(), src.ID)
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	// By ID, as the fetch may have moved it to another URL.
	if src, err = s.Store(r).SourceIn(r.Context(), f.ID, src.ID); err != nil {
		s.Fail(w, err)
		return
	}
	s.reportFetch(w, r, f, src, stats, done)
}

// reportFetch shows a source's page with how fetching it just now went.
func (s *Server) reportFetch(w http.ResponseWriter, r *http.Request, f store.Feed, src store.Source, stats builder.RefreshStats, done string) {
	if stats.Failed > 0 {
		site.RedirectErr(w, r, sourcePath(f, src.ID), fmt.Sprintf("%s %s, but fetching it failed: %s", done, noticeName(src), src.LastError))
		return
	}
	site.Redirect(w, r, sourcePath(f, src.ID), fmt.Sprintf("%s %s (%d new %s).", done, noticeName(src),
		stats.NewItems, plural(stats.NewItems, "story", "stories")))
}

// noticeName is what a message after a form post calls the source: its name,
// or without one its host. Such a message goes in the next page's address,
// which web servers log, and the source's URL can hold a secret.
func noticeName(src store.Source) string {
	if name := src.DisplayName(); name != src.URL {
		return name
	}
	return builder.HostOf(src.URL)
}

// limitText shows a source's stories per edition in a field, empty for no cap.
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
	sources, err := s.Store(r).ListSources(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	sections, err := s.Store(r).ListSections(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	var buf bytes.Buffer
	if err := opml.Write(&buf, opml.FromFeed(f, store.Groups(sections, sources)), time.Now()); err != nil {
		s.Fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.opml"`, textutil.Slug(f.Name)))
	w.Write(buf.Bytes())
}
