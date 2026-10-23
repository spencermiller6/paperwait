package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/config"
	"myfeed/internal/store"
	"myfeed/internal/theme"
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

// themeChoice is one option in the settings page's theme picker.
type themeChoice struct {
	Slug        string
	Name        string
	Description string
	Swatches    []string
	Checked     bool
	Imported    bool
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	set, themes, err := s.appearance(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	choices := []themeChoice{{Slug: theme.Auto, Name: "Automatic", Description: "Light or Dark, following your system",
		Swatches: []string{theme.Light.Colors.Paper, theme.Light.Colors.Ink, theme.Dark.Colors.Paper, theme.Dark.Colors.Ink}}}
	for _, t := range append(theme.BuiltIns[:len(theme.BuiltIns):len(theme.BuiltIns)], themes...) {
		c := themeChoice{Slug: t.Slug, Name: t.Name, Swatches: t.Swatches(), Imported: !t.BuiltIn}
		switch {
		case t.Slug == theme.Light.Slug:
			c.Description = "The newspaper look"
		case t.Author != "":
			c.Description = "By " + t.Author
		}
		choices = append(choices, c)
	}
	// An unknown choice (such as a deleted theme) shows as Automatic, which it acts as.
	if _, ok := theme.Find(set.Theme, themes); !ok {
		set.Theme = theme.Auto
	}
	for i := range choices {
		choices[i].Checked = choices[i].Slug == set.Theme
	}
	filters, err := s.Store.ListFilters(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	fields, err := s.fieldsPanel(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	data := struct {
		store.Settings
		Themes     []themeChoice
		PreviewCSS template.CSS
		Filters    filtersPanel
		Fields     fieldsPanel
	}{set, choices, template.CSS(theme.PreviewCSS(themes)), settingsFilters(filters), fields}
	s.render(w, r, "settings", page{Title: "Settings", Nav: "settings", Data: data})
}

// appearance returns the settings along with the imported themes, ready to use.
func (s *Server) appearance(ctx context.Context) (store.Settings, []theme.Theme, error) {
	set, err := s.Store.GetSettings(ctx)
	if err != nil {
		return set, nil, err
	}
	stored, err := s.Store.ListThemes(ctx)
	if err != nil {
		return set, nil, err
	}
	themes := make([]theme.Theme, len(stored))
	for i, t := range stored {
		themes[i] = theme.Scheme{Name: t.Name, Author: t.Author, Variant: t.Variant, Palette: t.Palette}.Theme(t.Slug)
	}
	return set, themes, nil
}

// updateSettings changes some settings and saves them all.
func (s *Server) updateSettings(ctx context.Context, change func(*store.Settings)) error {
	set, err := s.Store.GetSettings(ctx)
	if err != nil {
		return err
	}
	change(&set)
	return s.Store.SaveSettings(ctx, set)
}

func (s *Server) chooseTheme(w http.ResponseWriter, r *http.Request) {
	_, themes, err := s.appearance(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	slug := r.FormValue("theme")
	t, ok := theme.Find(slug, themes)
	if !ok && slug != theme.Auto {
		redirectErr(w, r, "/settings#appearance", "That theme no longer exists.")
		return
	}
	if err := s.updateSettings(r.Context(), func(set *store.Settings) { set.Theme = slug }); err != nil {
		s.fail(w, err)
		return
	}
	name := "Automatic"
	if ok {
		name = t.Name
	}
	redirect(w, r, "/settings#appearance", fmt.Sprintf("Theme set to %s.", name))
}

// importTheme adds a Base16 or Base24 scheme file as a theme and switches to
// it. Importing a scheme with the same name again replaces it.
func (s *Server) importTheme(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	file, _, err := r.FormFile("scheme")
	if errors.Is(err, http.ErrMissingFile) {
		redirectErr(w, r, "/settings#appearance", "Choose a scheme file to import.")
		return
	} else if err != nil {
		redirectErr(w, r, "/settings#appearance", "Couldn't read the upload: "+err.Error())
		return
	}
	defer file.Close()
	scheme, err := theme.ParseScheme(file)
	if err != nil {
		redirectErr(w, r, "/settings#appearance", "That isn't a theme myfeed can use: "+err.Error()+".")
		return
	}
	slug := theme.SlugFor(scheme.Name)
	err = s.Store.SaveTheme(r.Context(), store.Theme{Slug: slug, Name: scheme.Name, Author: scheme.Author,
		Variant: scheme.Variant, Palette: scheme.Palette})
	if err == nil {
		err = s.updateSettings(r.Context(), func(set *store.Settings) { set.Theme = slug })
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/settings#appearance", fmt.Sprintf("Imported %s and switched to it.", scheme.Name))
}

func (s *Server) deleteTheme(w http.ResponseWriter, r *http.Request) {
	err := s.Store.DeleteTheme(r.Context(), r.PathValue("slug"))
	if errors.Is(err, store.ErrNotFound) {
		redirectErr(w, r, "/settings#appearance", "That theme was already deleted.")
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/settings#appearance", "Theme deleted.")
}

// saveCustomCSS stores the user's own CSS, from the text box or, if one was
// chosen, a file, which replaces it.
func (s *Server) saveCustomCSS(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		redirectErr(w, r, "/settings#css", "Couldn't read the form: "+err.Error())
		return
	}
	css := r.FormValue("custom_css")
	if file, _, err := r.FormFile("css_file"); err == nil {
		body, err := io.ReadAll(file)
		file.Close()
		if err != nil {
			redirectErr(w, r, "/settings#css", "Couldn't read the file: "+err.Error())
			return
		}
		css = string(body)
	}
	css = strings.TrimSpace(strings.ReplaceAll(css, "\r\n", "\n"))
	if err := theme.CheckCSS(css); err != nil {
		redirectErr(w, r, "/settings#css", capitalize(err.Error())+".")
		return
	}
	if err := s.updateSettings(r.Context(), func(set *store.Settings) { set.CustomCSS = css }); err != nil {
		s.fail(w, err)
		return
	}
	msg := "Custom CSS applied."
	if css == "" {
		msg = "Custom CSS removed."
	}
	redirect(w, r, "/settings#css", msg)
}

// safeCSS keeps CSS inside its <style> element: "</" can't appear in valid
// CSS except in a string, where "<\/" means the same.
func safeCSS(css string) string { return strings.ReplaceAll(css, "</", `<\/`) }

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	n, err := parseLimit(r.FormValue("max_per_source"), true)
	if err != nil {
		redirectErr(w, r, "/settings", capitalize(err.Error())+".")
		return
	}
	set, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	set.MaxPerSource = n
	if err := s.Store.SaveSettings(r.Context(), set); err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/settings", "Saved.")
}

// exportConfig downloads the whole setup as a JSON file.
// exportConfig downloads the whole setup, or with ?part=settings, only the
// settings, themes, filters and fields.
func (s *Server) exportConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.Export(r.Context(), s.Store)
	if err != nil {
		s.fail(w, err)
		return
	}
	name := "myfeed"
	if r.URL.Query().Get("part") == "settings" {
		cfg, name = cfg.SettingsOnly(), "myfeed-settings"
	}
	var buf bytes.Buffer
	if err := config.Write(&buf, cfg); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.json"`, name, time.Now().Format("2006-01-02")))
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
	before, err := s.Store.ListAllSources(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	res, err := config.Import(r.Context(), s.Store, cfg)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.fetchAdded(r, before)
	redirect(w, r, "/settings#config", "Imported: "+res.String()+".")
}
