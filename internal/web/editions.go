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

	"myfeed/internal/deliver"
	"myfeed/internal/store"
)

// editionLimit caps the archive page; older editions stay on disk.
const editionLimit = 200

// editionView is one row on the archive page.
type editionView struct {
	ID    int64
	Feed  string
	Date  string // "Friday, 16 October 2026"
	Time  string // "06:00"
	Items int
	Early bool // published before its block ended
}

// editions lists past editions, newest first, or with ?series= only one
// feed's, whether or not the feed still exists.
func (s *Server) editions(w http.ResponseWriter, r *http.Request) {
	var series int64
	if raw := r.URL.Query().Get("series"); raw != "" {
		var err error
		if series, err = strconv.ParseInt(raw, 10, 64); err != nil || series == 0 {
			http.NotFound(w, r)
			return
		}
	}
	es, err := s.Store.ListEditions(r.Context(), editionLimit, series)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := struct {
		Series   int64  // the feed shown, or zero for all
		Feed     string // its name on its latest edition
		Editions []editionView
	}{Series: series, Editions: make([]editionView, len(es))}
	for i, e := range es {
		// Dated by the end of what it covers, which for an edition made
		// after missed runs is earlier than when it was made.
		end := e.Period.End.In(location(e.Timezone))
		data.Editions[i] = editionView{
			ID:    e.ID,
			Feed:  e.FeedName,
			Date:  end.Format("Monday, 2 January 2006"),
			Time:  end.Format("15:04"),
			Items: e.ItemCount,
			Early: e.Partial(),
		}
	}
	title := "Editions"
	if series != 0 && len(es) > 0 {
		data.Feed = es[0].FeedName
		title = data.Feed + " editions"
	}
	s.render(w, r, "editions", page{Title: title, Nav: "editions", Data: data})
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

// editionNav goes above an edition, to step through its feed's editions.
var editionNav = template.Must(template.New("nav").Parse(`<nav style="max-width:640px;margin:0 auto 12px;display:flex;gap:12px;
align-items:baseline;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">
<span style="flex:1">{{if .Older}}<a href="/editions/{{.Older.ID}}" rel="prev" style="color:inherit">← {{.Older.Label}}</a>{{end}}</span>
<a href="/?series={{.Series}}" style="color:inherit">All {{.Feed}} editions</a>
<span style="flex:1;text-align:right">{{if .Newer}}<a href="/editions/{{.Newer.ID}}" rel="next" style="color:inherit">{{.Newer.Label}} →</a>{{end}}</span>
</nav>
{{- if .Replaced}}
<p style="max-width:640px;margin:0 auto 12px;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">An earlier version of
this edition. <a href="/editions/{{.Replaced}}" style="color:inherit">See the one that replaced it</a>.</p>
{{- else if .Partial}}
<p style="max-width:640px;margin:0 auto 12px;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">Published early, with
the stories up to {{.Partial}}. The complete edition replaces it at {{.BlockEnd}}.</p>
{{- end}}
`))

// editionLink is a neighbouring edition in editionNav.
type editionLink struct {
	ID    int64
	Label string // "Tue Oct 20, 06:00"
}

// editionTime is when an edition's period ends, for steps between editions.
func editionTime(d store.Edition) string {
	return d.Period.End.In(location(d.Timezone)).Format("Mon Jan 2, 15:04")
}

// edition serves the HTML file recorded for a delivery, with links to the
// feed's editions before and after it. Only paths stored by AddEdition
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
	older, newer, hasOlder, hasNewer, err := s.Store.AdjacentEditions(r.Context(), d)
	if err != nil {
		s.fail(w, err)
		return
	}
	nav := struct {
		Feed              string
		Series, Replaced  int64
		Older, Newer      *editionLink
		Partial, BlockEnd string
	}{Feed: d.FeedName, Series: d.Series, Replaced: d.ReplacedBy}
	if hasOlder {
		nav.Older = &editionLink{older.ID, editionTime(older)}
	}
	if hasNewer {
		nav.Newer = &editionLink{newer.ID, editionTime(newer)}
	}
	if d.Partial() {
		nav.Partial = editionTime(d)
		nav.BlockEnd = d.BlockEnd.In(location(d.Timezone)).Format("Mon Jan 2, 15:04")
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
