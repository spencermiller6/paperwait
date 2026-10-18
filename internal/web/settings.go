package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"myfeed/internal/store"
)

// maxLimit bounds every stories-per-source field.
const maxLimit = 100

// parseLimit reads a stories-per-source field. Empty means inherit (zero)
// unless required is set.
func parseLimit(raw string, required bool) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" && !required {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxLimit {
		return 0, fmt.Errorf("stories per source should be a whole number from 1 to %d", maxLimit)
	}
	return n, nil
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	set, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "settings", page{Title: "Settings", Nav: "settings", Data: set})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	n, err := parseLimit(r.FormValue("max_per_source"), true)
	if err != nil {
		redirectErr(w, r, "/settings", capitalize(err.Error())+".")
		return
	}
	if err := s.Store.SaveSettings(r.Context(), store.Settings{MaxPerSource: n}); err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/settings", "Saved.")
}
