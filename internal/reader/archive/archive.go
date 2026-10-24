// Package archive is the reader's web pages: every feed's latest edition,
// a feed's editions, and an edition itself, rendered as it's read.
package archive

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"slices"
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

var editionsPage = site.Parse("editions", templates, "templates/editions.html.tmpl")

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
	mux.HandleFunc("GET /feeds/{id}/editions/{block}", s.edition)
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
	feeds, err := s.Store.ListFeeds(r.Context())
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
	s.Render(w, r, editionsPage, site.Page{Title: f.Name + " editions", Nav: "editions", Data: data})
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

// editionNav goes above an edition, to step through its feed's editions.
var editionNav = template.Must(template.New("nav").Parse(`<nav style="max-width:640px;margin:0 auto 12px;display:flex;gap:12px;
align-items:baseline;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">
<span style="flex:1">{{with .Older}}<a href="{{.URL}}" rel="prev" style="color:inherit">← {{.Label}}</a>{{end}}</span>
<a href="{{.All}}" style="color:inherit">All {{.Feed}} editions</a>
<span style="flex:1;text-align:right">{{with .Newer}}<a href="{{.URL}}" rel="next" style="color:inherit">{{.Label}} →</a>{{end}}</span>
</nav>
`))

// An editionStep is the edition before or after one, in editionNav.
type editionStep struct {
	URL   string
	Label string // "Tue Oct 20, 06:00"
}

func editionStepOf(f store.Feed, end time.Time) *editionStep {
	return &editionStep{URL: EditionPath(f, end), Label: end.In(site.Location(f.Timezone)).Format("Mon Jan 2, 15:04")}
}

// edition renders a feed's edition of one of its blocks, with links to the
// editions either side.
func (s *Server) edition(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	end, err := time.Parse(blockFormat, r.PathValue("block"))
	if err != nil || !builder.IsRun(f, end) {
		http.NotFound(w, r)
		return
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
	d, err := reader.Build(r.Context(), s.Store, f, end)
	if err != nil {
		s.Fail(w, err)
		return
	}
	out, err := d.Render()
	if err != nil {
		s.Fail(w, err)
		return
	}
	nav := struct {
		Feed, All    string
		Older, Newer *editionStep
	}{Feed: f.Name, All: site.FeedPath(f) + "/editions"}
	if prev := schedule.Prev(f.Schedule, f.Timezone, end); !prev.IsZero() && !prev.Before(first) {
		nav.Older = editionStepOf(f, prev)
	}
	if next := schedule.Next(f.Schedule, f.Timezone, end); !next.IsZero() && !next.After(last) {
		nav.Newer = editionStepOf(f, next)
	}
	var buf bytes.Buffer
	if err := editionNav.Execute(&buf, nav); err != nil {
		s.Fail(w, err)
		return
	}
	// Just inside <body>, or first if there's none.
	body := []byte(out.HTML)
	at := 0
	if i := bytes.Index(body, []byte("<body")); i >= 0 {
		if j := bytes.IndexByte(body[i:], '>'); j >= 0 {
			at = i + j + 1
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(body[:at])
	w.Write(buf.Bytes())
	w.Write(body[at:])
}
