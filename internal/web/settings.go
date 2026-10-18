package web

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/config"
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

// exportConfig downloads the whole setup as a JSON file.
func (s *Server) exportConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.Export(r.Context(), s.Store)
	if err != nil {
		s.fail(w, err)
		return
	}
	var buf bytes.Buffer
	if err := config.Write(&buf, cfg); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="myfeed-%s.json"`, time.Now().Format("2006-01-02")))
	w.Write(buf.Bytes())
}

// importConfig applies an uploaded configuration file. The file is checked
// in full first, so a mistake in it changes nothing.
func (s *Server) importConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	file, _, err := r.FormFile("config")
	if errors.Is(err, http.ErrMissingFile) {
		redirectErr(w, r, "/settings#config", "Choose a configuration file to import.")
		return
	} else if err != nil {
		redirectErr(w, r, "/settings#config", "Couldn't read the upload: "+err.Error())
		return
	}
	defer file.Close()
	cfg, err := config.Read(file)
	if err != nil {
		redirectErr(w, r, "/settings#config", "Nothing was imported. "+capitalize(err.Error())+".")
		return
	}
	res, err := config.Import(r.Context(), s.Store, cfg)
	if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/settings#config", "Imported: "+res.String()+".")
}
