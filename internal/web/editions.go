package web

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/store"
)

// editionLimit caps the archive page; older editions stay on disk.
const editionLimit = 200

// viewCookie remembers whether the archive shows editions by feed or all
// together.
const viewCookie = "editions_view"

// Ways to see the archive.
const (
	viewByFeed = "feeds"
	viewAll    = "all"
)

// editionView is one row on the archive page: an edition, or on a feed's
// timeline, a block of its schedule without one.
type editionView struct {
	ID      int64 // zero for a block without an edition
	Feed    string
	Date    string // "Friday, 16 October 2026"
	Time    string // "06:00"
	Items   int
	Preview bool   // published before its block ended, with its stories so far
	Late    bool   // made well after its block ended
	Block   string // where to build a block without an edition; empty if it has no stories
	at      time.Time
}

func editionViewOf(e store.Edition) editionView {
	// Dated by its block, whenever it was made.
	end := e.BlockEnd.In(location(e.Timezone))
	return editionView{ID: e.ID, Feed: e.FeedName, Date: end.Format("Monday, 2 January 2006"), Time: end.Format("15:04"),
		Items: e.ItemCount, Preview: e.Preview(), Late: e.Late(), at: e.BlockEnd}
}

// seriesView is one feed on the archive page by feed.
type seriesView struct {
	Series int64
	Feed   string
	Count  int
	Date   string // of its latest edition
	Time   string
}

// archivePage is what the "editions" template needs.
type archivePage struct {
	View     string // viewByFeed or viewAll, for the toggle; empty on one feed's page
	Series   int64  // the feed shown, or zero
	Feed     string
	Editions []editionView
	Feeds    []seriesView
	Timeline bool   // Editions are one feed's blocks, with or without editions
	Schedule string // the feed's schedule in words, on its timeline
	Older    string // the timeline's next page back, if there is one
	Newest   bool   // a timeline page other than the first, which links back to it
}

// editions shows the archive: one feed's editions with ?series=, or
// otherwise every feed's, one row each or all editions together, as the
// viewer last chose.
func (s *Server) editions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Has("series") {
		series, err := strconv.ParseInt(q.Get("series"), 10, 64)
		if err != nil || series == 0 {
			http.NotFound(w, r)
			return
		}
		s.seriesPage(w, r, series)
		return
	}
	view := q.Get("view")
	if view == viewByFeed || view == viewAll {
		http.SetCookie(w, &http.Cookie{Name: viewCookie, Value: view, Path: "/", MaxAge: 365 * 24 * 60 * 60,
			SameSite: http.SameSiteLaxMode})
	} else if c, err := r.Cookie(viewCookie); err == nil && c.Value == viewAll {
		view = viewAll
	} else {
		view = viewByFeed
	}
	data := archivePage{View: view}
	if view == viewAll {
		es, err := s.Store.ListEditions(r.Context(), editionLimit, 0)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, e := range es {
			data.Editions = append(data.Editions, editionViewOf(e))
		}
	} else {
		sums, err := s.Store.ListSeries(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, sum := range sums {
			v := editionViewOf(sum.Latest)
			data.Feeds = append(data.Feeds, seriesView{Series: sum.Series, Feed: v.Feed, Count: sum.Count, Date: v.Date, Time: v.Time})
		}
	}
	s.render(w, r, "editions", page{Title: "Editions", Nav: "editions", Data: data})
}

// deleteEdition removes an edition from the archive, with the earlier
// versions it replaced and their files when the deliverer can take them
// back. What its feed publishes next isn't affected.
func (s *Server) deleteEdition(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	gone, err := s.Store.DeleteEdition(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	if rm, ok := s.Pipeline.Deliverer.(deliver.Remover); ok {
		for _, e := range gone {
			if err := rm.Remove(e.Destination); err != nil {
				s.Log.Warn("remove edition files", "edition", e.ID, "err", err)
			}
		}
	}
	back := "/"
	if series := r.FormValue("series"); series != "" {
		back += "?" + url.Values{"series": {series}}.Encode()
	}
	e := gone[0]
	redirect(w, r, back, fmt.Sprintf("Deleted the %s edition of %s.",
		e.Period.End.In(location(e.Timezone)).Format("2 January 2006, 15:04"), e.FeedName))
}

// editionNav goes above an edition, to step through its feed's timeline.
var editionNav = template.Must(template.New("nav").Parse(`<nav style="max-width:640px;margin:0 auto 12px;display:flex;gap:12px;
align-items:baseline;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">
<span style="flex:1">{{with .Older}}<a href="{{.URL}}" rel="prev" style="color:inherit">← {{.Label}}</a>{{if .New}} (not made yet){{end}}{{end}}</span>
<a href="/?series={{.Series}}" style="color:inherit">All {{.Feed}} editions</a>
<span style="flex:1;text-align:right">{{with .Newer}}{{if .New}}(not made yet) {{end}}<a href="{{.URL}}" rel="next" style="color:inherit">{{.Label}} →</a>{{end}}</span>
</nav>
{{- if .Replaced}}
<p style="max-width:640px;margin:0 auto 12px;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">An earlier version of
this edition. <a href="/editions/{{.Replaced}}" style="color:inherit">See the one that replaced it</a>.</p>
{{- else if .Preview}}
<p style="max-width:640px;margin:0 auto 12px;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">Preview, with the
stories up to {{.Preview}}. The full edition replaces it at {{.BlockEnd}}.</p>
{{- else if .Made}}
<p style="max-width:640px;margin:0 auto 12px;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">Made {{.Made}}, after
its block ended, from the stories stored then and the feed's settings at the time.</p>
{{- end}}
`))

// editionTime is when an edition's block ends, for steps between editions.
func editionTime(d store.Edition) string {
	t := d.BlockEnd.In(location(d.Timezone)).Format("Mon Jan 2, 15:04")
	if d.Preview() {
		t += " (preview)"
	}
	return t
}

// edition serves the HTML file recorded for a delivery, with links to what
// comes before and after it on its feed's timeline. Only paths stored by AddEdition
// are ever read, never anything taken from the request.
func (s *Server) edition(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.Store.GetEdition(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	body, err := os.ReadFile(d.Destination)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "This edition's file is no longer on disk.", http.StatusGone)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	older, newer, err := s.steps(r, d)
	if err != nil {
		s.fail(w, err)
		return
	}
	nav := struct {
		Feed                    string
		Series, Replaced        int64
		Older, Newer            *timelineStep
		Preview, BlockEnd, Made string
	}{Feed: d.FeedName, Series: d.Series, Replaced: d.ReplacedBy, Older: older, Newer: newer}
	loc := location(d.Timezone)
	if d.Preview() {
		nav.Preview = d.Period.End.In(loc).Format("Mon Jan 2, 15:04")
		nav.BlockEnd = d.BlockEnd.In(loc).Format("Mon Jan 2, 15:04")
	} else if d.Late() {
		nav.Made = d.SentAt.In(loc).Format("Mon Jan 2, 15:04")
	}
	var buf bytes.Buffer
	if err := editionNav.Execute(&buf, nav); err != nil {
		s.fail(w, err)
		return
	}
	// Just inside <body>, or first if there's none.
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
