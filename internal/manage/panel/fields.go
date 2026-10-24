package panel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"myfeed/internal/reader/site"
	"myfeed/internal/store"
)

// Fields are managed under Settings, where each has small forms to rename
// it, move it up or down, or delete it, like sections on the feed page.
// Sources give their values on their own pages.

const fieldsAnchor = "/settings#fields"

// fieldRow is one field in the Settings list.
type fieldRow struct {
	ID          int64
	Name        string
	Fills       string // what it shows without a value, for the hint; empty if nothing
	Uses        int    // sources with a value of their own
	First, Last bool
}

// DeleteConfirm is the question asked before deleting.
func (f fieldRow) DeleteConfirm() string {
	if f.Uses == 0 {
		return fmt.Sprintf("Delete the field %s?", f.Name)
	}
	return fmt.Sprintf("Delete the field %s and its values for %d %s?", f.Name, f.Uses, plural(f.Uses, "source", "sources"))
}

var fillLabels = map[store.Fill]string{store.FillAuthor: "the feed's own author"}

// fieldsPanel is what the Settings page's Fields section needs.
type fieldsPanel struct {
	Rows    []fieldRow
	Missing []store.Field // built-in fields that were deleted, to add back
}

func (s *Server) fieldsPanel(ctx context.Context) (fieldsPanel, error) {
	var p fieldsPanel
	fields, err := s.Store.ListFields(ctx)
	if err != nil {
		return p, err
	}
	uses, err := s.Store.FieldUses(ctx)
	if err != nil {
		return p, err
	}
	filled := map[store.Fill]bool{}
	for i, f := range fields {
		filled[f.Fills] = true
		p.Rows = append(p.Rows, fieldRow{ID: f.ID, Name: f.Name, Fills: fillLabels[f.Fills], Uses: uses[f.ID],
			First: i == 0, Last: i == len(fields)-1})
	}
	for _, f := range store.BuiltInFields {
		if !filled[f.Fills] {
			p.Missing = append(p.Missing, f)
		}
	}
	return p, nil
}

// fieldFromPath loads the {fid} field, writing a 404 and returning false if
// there isn't one.
func (s *Server) fieldFromPath(w http.ResponseWriter, r *http.Request) (store.Field, bool) {
	id, err := strconv.ParseInt(r.PathValue("fid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Field{}, false
	}
	f, err := s.Store.GetField(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return f, false
	} else if err != nil {
		s.Fail(w, err)
		return f, false
	}
	return f, true
}

func fieldAnchor(id int64) string { return "/settings#field-" + strconv.FormatInt(id, 10) }

// fieldName reads and checks the posted name, returning a problem if it's
// unusable.
func fieldName(r *http.Request) (string, string) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		return "", "A field needs a name."
	}
	return name, ""
}

func (s *Server) createField(w http.ResponseWriter, r *http.Request) {
	name, problem := fieldName(r)
	if problem != "" {
		site.RedirectErr(w, r, fieldsAnchor, problem)
		return
	}
	f, err := s.Store.CreateField(r.Context(), name, store.FillNone)
	if errors.Is(err, store.ErrExists) {
		site.RedirectErr(w, r, fieldsAnchor, fmt.Sprintf("There's already a field called %q.", name))
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, fieldAnchor(f.ID), fmt.Sprintf("Added the field %s.", name))
}

func (s *Server) renameField(w http.ResponseWriter, r *http.Request) {
	f, ok := s.fieldFromPath(w, r)
	if !ok {
		return
	}
	name, problem := fieldName(r)
	if problem != "" {
		site.RedirectErr(w, r, fieldAnchor(f.ID), problem)
		return
	}
	err := s.Store.RenameField(r.Context(), f.ID, name)
	if errors.Is(err, store.ErrExists) {
		site.RedirectErr(w, r, fieldAnchor(f.ID), fmt.Sprintf("There's already a field called %q.", name))
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, fieldAnchor(f.ID), fmt.Sprintf("Renamed %s to %s.", f.Name, name))
}

func (s *Server) moveField(w http.ResponseWriter, r *http.Request) {
	f, ok := s.fieldFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store.MoveField(r.Context(), f.ID, r.FormValue("dir") == "up"); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, fieldAnchor(f.ID), "")
}

func (s *Server) deleteField(w http.ResponseWriter, r *http.Request) {
	f, ok := s.fieldFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteField(r.Context(), f.ID); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, fieldsAnchor, fmt.Sprintf("Deleted the field %s.", f.Name))
}

// restoreField adds a deleted built-in field back.
func (s *Server) restoreField(w http.ResponseWriter, r *http.Request) {
	f, err := s.Store.RestoreField(r.Context(), store.Fill(r.FormValue("fills")))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "no such built-in field", http.StatusBadRequest)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, fieldAnchor(f.ID), fmt.Sprintf("Added the field %s back.", f.Name))
}
