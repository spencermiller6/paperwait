// Package archive is the reader's web pages: every feed's latest edition,
// a feed's editions, an edition itself or one section or source of it,
// rendered as it's read, and the stories saved from them.
package archive

import (
	"embed"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/builder"
	"myfeed/internal/builder/schedule"
	"myfeed/internal/reader"
	"myfeed/internal/reader/site"
	"myfeed/internal/store"
)

// A feed's editions are the blocks of its schedule that have ended, from
// the one its oldest stored story falls in. Each is rendered from the
// stored stories with the feed's settings as they are when it's read, so
// nothing about an edition is kept, and nothing shows when its stories
// were fetched.

//go:embed templates/*
var templates embed.FS

var (
	editionsPage = site.Parse("editions", templates, "templates/editions.html.tmpl")
	savedPage    = site.Parse("saved", templates, "templates/saved.html.tmpl")
	editionPage  = site.Parse("edition", templates, "templates/edition.html.tmpl")
)

// A Server serves the reader's pages.
type Server struct {
	site.Site
	Builder *builder.Builder
}

// Register adds the reader's pages to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.editions)
	mux.HandleFunc("GET /feeds/{id}/latest", s.latest)
	mux.HandleFunc("GET /feeds/{id}/editions", s.feedEditions)
	mux.HandleFunc("GET /feeds/{id}/editions/{block}", s.edition(""))
	mux.HandleFunc("GET /feeds/{id}/editions/{block}/sections/{part}", s.edition("sections"))
	mux.HandleFunc("GET /feeds/{id}/editions/{block}/sources/{part}", s.edition("sources"))
	mux.HandleFunc("GET /saved", s.saved)
	mux.HandleFunc("POST /saved/{id}/remove", s.removeSaved)
	mux.HandleFunc("POST /stories/{id}/save", s.saveStory)
}

// editionsPageSize is how many editions a page of a feed's has.
const editionsPageSize = 30

// blockFormat names a block in an edition's address, by the run that ends
// it, in UTC so it's never ambiguous.
const blockFormat = "2006-01-02T15:04Z"

// EditionPath is the address of f's edition of the block ending at end, on
// the web UI.
func EditionPath(f store.Feed, end time.Time) string {
	return site.FeedPath(f) + "/editions/" + end.UTC().Format(blockFormat)
}

// partPath is the address of the edition of just one section or source
// (kind "sections" or "sources") of the block ending at end.
func partPath(f store.Feed, end time.Time, kind string, id int64) string {
	return EditionPath(f, end) + "/" + kind + "/" + strconv.FormatInt(id, 10)
}

// editionView is one edition in a list.
type editionView struct {
	URL  string
	Feed string
	Date string // "Friday, 16 October 2026"
	Time string // "06:00"
	at   time.Time
}

func editionViewOf(f store.Feed, end time.Time) editionView {
	at := end.In(site.Location(f.Timezone))
	return editionView{URL: EditionPath(f, end), Feed: f.Name, Date: at.Format("Monday, 2 January 2006"),
		Time: at.Format("15:04"), at: end}
}

// archivePage is what the "editions" template needs: every feed's latest
// edition, or one feed's editions.
type archivePage struct {
	Feeds    []editionView
	Feed     *feedHeader // the feed whose editions are listed
	Editions []editionView
	Older    string // the feed's next page back, if there is one
	Newest   bool   // a page other than the feed's first, which links back to it
}

// editions lists every feed's latest edition, the newest first.
func (s *Server) editions(w http.ResponseWriter, r *http.Request) {
	feeds, err := s.Store(r).ListFeeds(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	var data archivePage
	now := time.Now()
	for _, f := range feeds {
		if _, last, ok, err := s.Builder.Blocks(r.Context(), f, now); err != nil {
			s.Fail(w, err)
			return
		} else if ok {
			data.Feeds = append(data.Feeds, editionViewOf(f, last))
		}
	}
	slices.SortStableFunc(data.Feeds, func(a, b editionView) int { return b.at.Compare(a.at) })
	s.Render(w, r, editionsPage, site.Page{Title: "Editions", Nav: "editions", Data: data})
}

// feedEditions lists a feed's editions, newest first, a page at a time:
// ?before= is the block a page goes back from.
func (s *Server) feedEditions(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	first, last, ok, err := s.Builder.Blocks(r.Context(), f, time.Now())
	if err != nil {
		s.Fail(w, err)
		return
	}
	data := archivePage{Feed: headerOf(f)}
	if raw := r.URL.Query().Get("before"); raw != "" {
		before, err := time.Parse(blockFormat, raw)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		last, data.Newest = schedule.Prev(f.Schedule, f.Timezone, before), true
	}
	for end := last; ok && !end.IsZero() && !end.Before(first); end = schedule.Prev(f.Schedule, f.Timezone, end) {
		if len(data.Editions) == editionsPageSize {
			data.Older = site.FeedPath(f) + "/editions?before=" + data.Editions[len(data.Editions)-1].at.UTC().Format(blockFormat)
			break
		}
		data.Editions = append(data.Editions, editionViewOf(f, end))
	}
	s.Render(w, r, editionsPage, site.Page{Title: f.Name + " editions", Nav: "editions", Data: data,
		Trail: []site.Link{{URL: "/", Label: "Editions"}, {Label: f.Name}}})
}

// feedHeader heads a feed's editions.
type feedHeader struct {
	ID       int64
	Name     string
	Describe string // its schedule in words
	Next     string // when its next edition comes out
}

func headerOf(f store.Feed) *feedHeader {
	next := schedule.Next(f.Schedule, f.Timezone, time.Now()).In(site.Location(f.Timezone)).Format("Mon Jan 2, 15:04")
	return &feedHeader{ID: f.ID, Name: f.Name, Describe: schedule.Describe(f.Schedule), Next: next}
}

// latest opens the feed's latest edition.
func (s *Server) latest(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	_, last, ok, err := s.Builder.Blocks(r.Context(), f, time.Now())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if !ok {
		site.Redirect(w, r, site.FeedPath(f), "No editions yet. The first comes out "+headerOf(f).Next+".")
		return
	}
	http.Redirect(w, r, EditionPath(f, last), http.StatusSeeOther)
}

// edition renders a feed's edition of one of its blocks, or with kind
// "sections" or "sources" of one section or source in it, with links to the
// same either side: the blocks next to it, or with SkipEmpty set the nearest
// ones with something in them. Its headings link to their own sections' and sources'
// editions.
func (s *Server) edition(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.serveEdition(w, r, kind) }
}

func (s *Server) serveEdition(w http.ResponseWriter, r *http.Request, kind string) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	end, err := time.Parse(blockFormat, r.PathValue("block"))
	if err != nil || !builder.IsRun(f, end) {
		http.NotFound(w, r)
		return
	}
	var part reader.Part
	if kind != "" {
		id, err := strconv.ParseInt(r.PathValue("part"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if kind == "sections" {
			part.SectionID = id
		} else {
			part.SourceID = id
		}
	}
	first, last, ok, err := s.Builder.Blocks(r.Context(), f, time.Now())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if !ok || end.Before(first) || end.After(last) {
		http.NotFound(w, r)
		return
	}
	d, err := reader.BuildPart(r.Context(), s.Store(r), f, end, part)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	// pathAt is the address of this page in the block ending at at.
	pathAt := func(at time.Time) string { return EditionPath(f, at) }
	if kind != "" {
		id := part.SectionID + part.SourceID
		pathAt = func(at time.Time) string { return partPath(f, at, kind, id) }
	}
	linkTo := func(k string, current int64) func(int64) string {
		return func(id int64) string {
			if id == current {
				return "" // the page it's on
			}
			return partPath(f, end, k, id)
		}
	}
	d.Link(linkTo("sections", part.SectionID), linkTo("sources", part.SourceID))
	saved, err := s.Store(r).SavedItems(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	d.Saving(saved, func(id int64) string {
		return "/stories/" + strconv.FormatInt(id, 10) + "/save?" + url.Values{"back": {r.URL.Path}}.Encode()
	})
	content, err := d.Content()
	if err != nil {
		s.Fail(w, err)
		return
	}
	data := editionData{Content: content}
	step := func(at time.Time) *site.Link {
		return &site.Link{URL: pathAt(at), Label: at.In(site.Location(f.Timezone)).Format("Mon Jan 2, 15:04")}
	}
	// The trail goes up to the feed's editions; one section's or source's
	// goes on to the whole edition, by its date.
	trail := []site.Link{{URL: "/", Label: "Editions"}, {URL: site.FeedPath(f) + "/editions", Label: f.Name}}
	if kind != "" {
		trail = append(trail, *step(end))
		trail[len(trail)-1].URL = EditionPath(f, end)
	} else {
		data.All = &site.Link{URL: site.FeedPath(f) + "/editions", Label: "All " + f.Name + " editions"}
	}
	trail = append(trail, site.Link{}) // the masthead names this page
	prev, next := schedule.Prev(f.Schedule, f.Timezone, end), schedule.Next(f.Schedule, f.Timezone, end)
	settings, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if settings.SkipEmpty {
		if prev, err = reader.Nearest(r.Context(), s.Store(r), f, end, part, true); err == nil {
			next, err = reader.Nearest(r.Context(), s.Store(r), f, end, part, false)
		}
		if err != nil {
			s.Fail(w, err)
			return
		}
	}
	if !prev.IsZero() && !prev.Before(first) {
		data.Older = step(prev)
	}
	if !next.IsZero() && !next.After(last) {
		data.Newer = step(next)
	}
	s.Render(w, r, editionPage, site.Page{Title: d.Subject(), Nav: "editions", Trail: trail, Data: data})
}

// editionData is what the "edition" template needs: the edition's content,
// with links to the editions either side and, for a whole edition, to all
// of the feed's.
type editionData struct {
	Content      template.HTML
	Older, Newer *site.Link
	All          *site.Link
}

// savedView is one saved story on the Saved page.
type savedView struct {
	Title   string
	Link    string
	Summary string
	Meta    string // "Source · Feed · Author · Sep 19, 08:15"
	Remove  string // where its Remove button posts to
}

// saved lists the saved stories, the most recently saved first.
func (s *Server) saved(w http.ResponseWriter, r *http.Request) {
	stories, err := s.Store(r).ListSaved(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	views := make([]savedView, len(stories))
	for i, st := range stories {
		meta := st.SourceName + " · " + st.FeedName
		if st.Author != "" {
			meta += " · " + st.Author
		}
		meta += " · " + st.PublishedAt.In(site.Location(st.Timezone)).Format("Jan 2, 15:04")
		views[i] = savedView{Title: st.Title, Link: st.Link, Summary: reader.Excerpt(st.Summary), Meta: meta,
			Remove: "/saved/" + strconv.FormatInt(st.ID, 10) + "/remove"}
	}
	s.Render(w, r, savedPage, site.Page{Title: "Saved", Nav: "saved", Data: views})
}

// removeSaved removes a story from the Saved page.
func (s *Server) removeSaved(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.Store(r).RemoveSaved(r.Context(), id); err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, "/saved", http.StatusSeeOther)
}

// saveStory saves a story from an edition, or with saved=0 unsaves it, then
// goes back to it in the page ?back= names.
func (s *Server) saveStory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if r.FormValue("saved") == "0" {
		err = s.Store(r).UnsaveStory(r.Context(), id)
	} else {
		err = s.Store(r).SaveStory(r.Context(), id)
	}
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	// Only back to a page of this site.
	back := r.URL.Query().Get("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.HasPrefix(back, "/\\") {
		back = "/saved"
	}
	http.Redirect(w, r, back+"#story-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}
