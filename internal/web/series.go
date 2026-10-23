package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"myfeed/internal/schedule"
	"myfeed/internal/store"
)

// seriesPage shows one feed's editions, newest first, whether or not the
// feed still exists; while it does, with its schedule.
func (s *Server) seriesPage(w http.ResponseWriter, r *http.Request, series int64) {
	es, err := s.Store.ListEditions(r.Context(), editionLimit, series)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := archivePage{Series: series}
	for _, e := range es {
		data.Editions = append(data.Editions, editionViewOf(e))
	}
	if len(es) > 0 {
		data.Feed = es[0].FeedName
	}
	if f, err := s.Store.GetFeedByID(r.Context(), series); err == nil {
		data.Schedule = schedule.Describe(f.Schedule)
		if data.Feed == "" {
			data.Feed = f.Name
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	title := "Editions"
	if data.Feed != "" {
		title = data.Feed + " editions"
	}
	s.render(w, r, "editions", page{Title: title, Nav: "editions", Data: data})
}

// latest opens the edition of the feed's latest block that has ended, making
// it if it hasn't got one.
func (s *Server) latest(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	e, ok, err := s.Pipeline.Latest(r.Context(), f, time.Now())
	if err != nil {
		s.fail(w, err)
		return
	}
	if !ok {
		redirect(w, r, feedPath(f), "No editions yet. The first comes out "+feedRowOf(f, time.Now()).Next()+".")
		return
	}
	http.Redirect(w, r, "/editions/"+strconv.FormatInt(e.ID, 10), http.StatusSeeOther)
}
