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
// rename or move it, reorder it among its siblings, or delete it.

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

// sectionForm reads the name and parent fields shared by the create and edit forms.
func sectionForm(r *http.Request) (name string, parentID int64, problem string) {
	name = strings.TrimSpace(r.FormValue("name"))
	if raw := r.FormValue("parent"); raw != "" {
		var err error
		if parentID, err = strconv.ParseInt(raw, 10, 64); err != nil {
			return "", 0, "That section no longer exists."
		}
	}
	if name == "" {
		return "", 0, "A section needs a name."
	}
	return name, parentID, ""
}

// sectionErr explains a failed create or edit, or returns "" for an
// unexpected error.
func sectionErr(err error, name string) string {
	switch {
	case errors.Is(err, store.ErrExists):
		return fmt.Sprintf("There's already a section called %q there.", name)
	case errors.Is(err, store.ErrCycle):
		return "A section can't go inside itself or one of its own subsections."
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
	name, parentID, problem := sectionForm(r)
	if problem != "" {
		site.RedirectErr(w, r, site.FeedPath(f)+"#sections", problem)
		return
	}
	sec, err := s.Store(r).CreateSection(r.Context(), f.ID, parentID, name)
	if msg := sectionErr(err, name); msg != "" {
		site.RedirectErr(w, r, site.FeedPath(f)+"#sections", msg)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, sectionAnchor(f, sec.ID), fmt.Sprintf("Added section %s.", name))
}

func (s *Server) updateSection(w http.ResponseWriter, r *http.Request) {
	f, sec, ok := s.sectionFromPath(w, r)
	if !ok {
		return
	}
	name, parentID, problem := sectionForm(r)
	if problem != "" {
		site.RedirectErr(w, r, sectionAnchor(f, sec.ID), problem)
		return
	}
	err := s.Store(r).UpdateSection(r.Context(), f.ID, sec.ID, parentID, name)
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
	back := site.FeedPath(f)
	if sec.ParentID != 0 {
		back = sectionAnchor(f, sec.ParentID)
	}
	site.Redirect(w, r, back, fmt.Sprintf("Deleted section %s.", sec.Name))
}
