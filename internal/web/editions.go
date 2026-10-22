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

// editions lists past editions, newest first, or with ?feed= only one
// feed's, by name, whether or not the feed still exists.
func (s *Server) editions(w http.ResponseWriter, r *http.Request) {
	feed := r.URL.Query().Get("feed")
	ds, err := s.Store.ListDeliveries(r.Context(), editionLimit, feed)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := struct {
		Feed     string // the feed shown, or empty for all
		Editions []editionView
	}{Feed: feed, Editions: make([]editionView, len(ds))}
	for i, d := range ds {
		// Dated by the end of what it covers, which for an edition made
		// after missed runs is earlier than when it was made.
		end := d.Period.End.In(location(d.Timezone))
		data.Editions[i] = editionView{
			ID:    d.ID,
			Feed:  d.FeedName,
			Date:  end.Format("Monday, 2 January 2006"),
			Time:  end.Format("15:04"),
			Items: d.ItemCount,
			Early: d.Partial(),
		}
	}
	title := "Editions"
	if feed != "" {
		title = feed + " editions"
	}
	s.render(w, r, "editions", page{Title: title, Nav: "editions", Data: data})
}

// deleteEdition removes an edition from the archive, along with its files
// when the deliverer can take them back.
func (s *Server) deleteEdition(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.Store.DeleteDelivery(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	if rm, ok := s.Pipeline.Deliverer.(deliver.Remover); ok {
		if err := rm.Remove(d.Destination); err != nil {
			s.Log.Warn("remove edition files", "edition", id, "err", err)
		}
	}
	back := "/"
	if feed := r.FormValue("feed"); feed != "" {
		back += "?" + url.Values{"feed": {feed}}.Encode()
	}
	redirect(w, r, back, fmt.Sprintf("Deleted the %s edition of %s.",
		d.Period.End.In(location(d.Timezone)).Format("2 January 2006, 15:04"), d.FeedName))
}

// editionNav goes above an edition, to step through its feed's editions.
var editionNav = template.Must(template.New("nav").Parse(`<nav style="max-width:640px;margin:0 auto 12px;display:flex;gap:12px;
align-items:baseline;font:13px/1.4 Helvetica,Arial,sans-serif;color:#555">
<span style="flex:1">{{if .Older}}<a href="/editions/{{.Older.ID}}" rel="prev" style="color:inherit">← {{.Older.Label}}</a>{{end}}</span>
<a href="/?feed={{.Feed}}" style="color:inherit">All {{.Feed}} editions</a>
<span style="flex:1;text-align:right">{{if .Newer}}<a href="/editions/{{.Newer.ID}}" rel="next" style="color:inherit">{{.Newer.Label}} →</a>{{end}}</span>
</nav>
{{- if .Partial}}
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
func editionTime(d store.Delivery) string {
	return d.Period.End.In(location(d.Timezone)).Format("Mon Jan 2, 15:04")
}

// edition serves the HTML file recorded for a delivery, with links to the
// feed's editions before and after it. Only paths stored by RecordDelivery
// are ever read, never anything taken from the request.
func (s *Server) edition(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.Store.GetDelivery(r.Context(), id)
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
	older, newer, hasOlder, hasNewer, err := s.Store.AdjacentDeliveries(r.Context(), d)
	if err != nil {
		s.fail(w, err)
		return
	}
	nav := struct {
		Feed              string
		Older, Newer      *editionLink
		Partial, BlockEnd string
	}{Feed: d.FeedName}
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
