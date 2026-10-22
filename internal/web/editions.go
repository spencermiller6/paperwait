package web

import (
	"errors"
	"fmt"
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
		sent := d.SentAt.In(location(d.Timezone))
		data.Editions[i] = editionView{
			ID:    d.ID,
			Feed:  d.FeedName,
			Date:  sent.Format("Monday, 2 January 2006"),
			Time:  sent.Format("15:04"),
			Items: d.ItemCount,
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
		d.SentAt.In(location(d.Timezone)).Format("2 January 2006, 15:04"), d.FeedName))
}

// edition serves the HTML file recorded for a delivery. Only paths stored by
// RecordDelivery are ever read, never anything taken from the request.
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(body)
}
