package web

import (
	"errors"
	"net/http"
	"os"
	"strconv"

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

func (s *Server) editions(w http.ResponseWriter, r *http.Request) {
	ds, err := s.Store.ListDeliveries(r.Context(), editionLimit)
	if err != nil {
		s.fail(w, err)
		return
	}
	views := make([]editionView, len(ds))
	for i, d := range ds {
		sent := d.SentAt.In(location(d.Timezone))
		views[i] = editionView{
			ID:    d.ID,
			Feed:  d.FeedName,
			Date:  sent.Format("Monday, 2 January 2006"),
			Time:  sent.Format("15:04"),
			Items: d.ItemCount,
		}
	}
	s.render(w, r, "editions", page{Title: "Editions", Nav: "editions", Data: views})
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
