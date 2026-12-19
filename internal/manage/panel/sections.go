package panel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// Sections are managed from the feed page: each has its own small forms to
// rename it, reorder it, or delete it.

func sectionAnchor(f store.Feed, id int64) string {
	return site.FeedPath(f) + "#section-" + strconv.FormatInt(id, 10)
}

// sectionFromPath loads the {sid} section of the {id} feed, writing a 404
// and returning false if there isn't one.
func (s *Server) sectionFromPath(w http.ResponseWriter, r *http.Request) (store.Feed, store.Section, bool) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return f, store.Section{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("sid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return f, store.Section{}, false
	}
	sec, err := s.Store(r).GetSection(r.Context(), f.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return f, store.Section{}, false
	} else if err != nil {
		s.Fail(w, err)
		return f, store.Section{}, false
	}
	return f, sec, true
}

// sectionName reads the name field shared by the create and rename forms.
func sectionName(r *http.Request) (name string, problem string) {
	if name = strings.TrimSpace(r.FormValue("name")); name == "" {
		return "", "A section needs a name."
	}
	return name, ""
}

// sectionErr explains a failed create or edit, or returns "" for an
// unexpected error.
func sectionErr(err error, name string) string {
	switch {
	case errors.Is(err, store.ErrExists):
		return fmt.Sprintf("There's already a section called %q.", name)
	case errors.Is(err, store.ErrNotFound):
		return "That section no longer exists."
	}
	return ""
}

func (s *Server) createSection(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	name, problem := sectionName(r)
	if problem != "" {
		site.RedirectErr(w, r, site.FeedPath(f)+"#sections", problem)
		return
	}
	sec, err := s.Store(r).CreateSection(r.Context(), f.ID, name)
	if msg := sectionErr(err, name); msg != "" {
		site.RedirectErr(w, r, site.FeedPath(f)+"#sections", msg)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, sectionAnchor(f, sec.ID), fmt.Sprintf("Added section %s.", name))
}

func (s *Server) renameSection(w http.ResponseWriter, r *http.Request) {
	f, sec, ok := s.sectionFromPath(w, r)
	if !ok {
		return
	}
	name, problem := sectionName(r)
	if problem != "" {
		site.RedirectErr(w, r, sectionAnchor(f, sec.ID), problem)
		return
	}
	err := s.Store(r).RenameSection(r.Context(), f.ID, sec.ID, name)
	if msg := sectionErr(err, name); msg != "" {
		site.RedirectErr(w, r, sectionAnchor(f, sec.ID), msg)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, sectionAnchor(f, sec.ID), fmt.Sprintf("Saved section %s.", name))
}

func (s *Server) moveSection(w http.ResponseWriter, r *http.Request) {
	f, sec, ok := s.sectionFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store(r).MoveSection(r.Context(), f.ID, sec.ID, r.FormValue("dir") == "up"); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, sectionAnchor(f, sec.ID), "")
}

func (s *Server) deleteSection(w http.ResponseWriter, r *http.Request) {
	f, sec, ok := s.sectionFromPath(w, r)
	if !ok {
		return
	}
	err := s.Store(r).DeleteSection(r.Context(), f.ID, sec.ID)
	if errors.Is(err, store.ErrLastSection) {
		site.RedirectErr(w, r, sectionAnchor(f, sec.ID), fmt.Sprintf("%s is the feed's only section. Move its sources "+
			"into another section first.", sec.Name))
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, site.FeedPath(f), fmt.Sprintf("Deleted section %s.", sec.Name))
}
