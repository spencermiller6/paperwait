package panel

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/manage/config"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/reader/theme"
	"paperwait/internal/store"
)

// maxLimit bounds every stories field.
const maxLimit = 100

// parseLimit reads a stories field, named what in the error. Empty means
// no cap (zero).
func parseLimit(raw, what string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxLimit {
		return 0, fmt.Errorf("%s should be a whole number from 1 to %d, or empty", what, maxLimit)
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
	set, themes, err := s.Appearance(r)
	if err != nil {
		s.Fail(w, err)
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
	filters, err := s.Store(r).ListFilters(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	account, err := s.Accounts().GetAccount(r.Context(), site.AccountOf(r.Context()))
	if err != nil {
		s.Fail(w, err)
		return
	}
	backupCodes, err := s.Accounts().BackupCodesLeft(r.Context(), account.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	data := struct {
		store.Settings
		Themes      []themeChoice
		PreviewCSS  template.CSS
		Filters     filtersPanel
		Account     string // the email the account logs in with
		TwoFactor   bool   // whether logging in to it needs a code
		BackupCodes int    // how many backup codes it has left
		Motions     []site.Choice
		LinkPlaces  []site.Choice
		HomePages   []site.Choice
		HelpChoices []site.Choice
		DateOrders  []site.Choice
		Clocks      []site.Choice
		SavedPlaces []site.Choice
		ItemActions []site.Choice
		PickUps     []site.Choice
	}{set, choices, template.CSS(theme.PreviewCSS(themes)), settingsFilters(filters), account.Email, account.TwoFactor,
		backupCodes, site.Motions, site.LinkPlaces, site.HomePages, site.HelpChoices, site.DateOrders, site.Clocks,
		site.SavedPlaces, site.ItemActions, site.PickUpLayouts}
	s.render(w, r, "settings", site.Page{Title: "Settings", Nav: "settings", Data: data})
}

// updateSettings changes some settings and saves them all.
func (s *Server) updateSettings(r *http.Request, change func(*store.Settings)) error {
	st, ctx := s.Store(r), r.Context()
	set, err := st.GetSettings(ctx)
	if err != nil {
		return err
	}
	change(&set)
	return st.SaveSettings(ctx, set)
}

func (s *Server) chooseTheme(w http.ResponseWriter, r *http.Request) {
	_, themes, err := s.Appearance(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	slug := r.FormValue("theme")
	t, ok := theme.Find(slug, themes)
	if !ok && slug != theme.Auto {
		site.RedirectErr(w, r, "/settings#appearance", "That theme no longer exists.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.Theme = slug }); err != nil {
		s.Fail(w, err)
		return
	}
	name := "Automatic"
	if ok {
		name = t.Name
	}
	site.Redirect(w, r, "/settings#appearance", fmt.Sprintf("Theme set to %s.", name))
}

// chooseMotion sets whether the UI moves, such as the top bar sliding away.
func (s *Server) chooseMotion(w http.ResponseWriter, r *http.Request) {
	motion := r.FormValue("motion")
	name, ok := site.ChoiceName(site.Motions, motion)
	if !ok {
		site.RedirectErr(w, r, "/settings#motion", "Choose Automatic, On or Off.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.Motion = motion }); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#motion", fmt.Sprintf("Motion set to %s.", name))
}

// chooseHelp sets whether pages show their help text.
func (s *Server) chooseHelp(w http.ResponseWriter, r *http.Request) {
	help := r.FormValue("help")
	name, ok := site.ChoiceName(site.HelpChoices, help)
	if !ok {
		site.RedirectErr(w, r, "/settings#help", "Choose Show or Hide.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.Help = help }); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#help", fmt.Sprintf("Help and labels set to %s.", name))
}

// chooseLinks sets where the links to the site's pages go.
func (s *Server) chooseLinks(w http.ResponseWriter, r *http.Request) {
	links := r.FormValue("links")
	name, ok := site.ChoiceName(site.LinkPlaces, links)
	if !ok {
		site.RedirectErr(w, r, "/settings#links", "Choose Top bar or Sidebar.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.Links = links }); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#links", fmt.Sprintf("Links moved to the %s.", strings.ToLower(name)))
}

// chooseHome sets the page the site's address opens.
func (s *Server) chooseHome(w http.ResponseWriter, r *http.Request) {
	home := r.FormValue("home")
	name, ok := site.ChoiceName(site.HomePages, home)
	if !ok {
		site.RedirectErr(w, r, "/settings#home", "Choose Editions, Saved, Feeds, Filters or Settings.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.Home = home }); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#home", fmt.Sprintf("Home page set to %s.", name))
}

// chooseDates sets the order dates are shown in, and the clock times are.
func (s *Server) chooseDates(w http.ResponseWriter, r *http.Request) {
	order, clock := r.FormValue("date_order"), r.FormValue("clock")
	orderName, ok := site.ChoiceName(site.DateOrders, order)
	if !ok {
		site.RedirectErr(w, r, "/settings#dates", "Choose Month first, Day first or Year first.")
		return
	}
	clockName, ok := site.ChoiceName(site.Clocks, clock)
	if !ok {
		site.RedirectErr(w, r, "/settings#dates", "Choose 12-hour or 24-hour.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.DateOrder, set.Clock = order, clock }); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#dates", fmt.Sprintf("Dates set to %s, times to %s.", strings.ToLower(orderName), clockName))
}

// chooseNewSaved sets where a newly saved story goes in its folder.
func (s *Server) chooseNewSaved(w http.ResponseWriter, r *http.Request) {
	place := r.FormValue("new_saved")
	name, ok := site.ChoiceName(site.SavedPlaces, place)
	if !ok {
		site.RedirectErr(w, r, "/settings#saved", "Choose Top or Bottom.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.NewSaved = place }); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#saved", fmt.Sprintf("Newly saved stories now go at the %s.", strings.ToLower(name)))
}

// choosePickUp sets how items' checkboxes and drag handles are laid out.
func (s *Server) choosePickUp(w http.ResponseWriter, r *http.Request) {
	layout := r.FormValue("pick_up")
	name, ok := site.ChoiceName(site.PickUpLayouts, layout)
	if !ok {
		site.RedirectErr(w, r, "/settings#pick-up", "Choose Side by side or Stacked.")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.PickUp = layout }); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#pick-up", fmt.Sprintf("Checkboxes and handles set to %s.", strings.ToLower(name)))
}

// choosePinned sets which item actions show on items instead of in their ⋯
// menus.
func (s *Server) choosePinned(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		site.RedirectErr(w, r, "/settings#actions", "Couldn't read the form.")
		return
	}
	pinned := site.PinnedOnly(r.Form["pinned"])
	if err := s.updateSettings(r, func(set *store.Settings) { set.Pinned = pinned }); err != nil {
		s.Fail(w, err)
		return
	}
	msg := "All item actions are now in ⋯ menus."
	if len(pinned) > 0 {
		var names []string
		for _, a := range pinned {
			name, _ := site.ChoiceName(site.ItemActions, a)
			names = append(names, name)
		}
		msg = fmt.Sprintf("Pinned to items: %s.", strings.Join(names, ", "))
	}
	site.Redirect(w, r, "/settings#actions", msg)
}

// importTheme adds a Base16 or Base24 scheme file as a theme and switches to
// it. Importing a scheme with the same name again replaces it.
func (s *Server) importTheme(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	file, _, err := r.FormFile("scheme")
	if errors.Is(err, http.ErrMissingFile) {
		site.RedirectErr(w, r, "/settings#appearance", "Choose a scheme file to import.")
		return
	} else if err != nil {
		site.RedirectErr(w, r, "/settings#appearance", "Couldn't read the upload: "+err.Error())
		return
	}
	defer file.Close()
	scheme, err := theme.ParseScheme(file)
	if err != nil {
		site.RedirectErr(w, r, "/settings#appearance", "That isn't a theme paperwait can use: "+err.Error()+".")
		return
	}
	slug := theme.SlugFor(scheme.Name)
	err = s.Store(r).SaveTheme(r.Context(), store.Theme{Slug: slug, Name: scheme.Name, Author: scheme.Author,
		Variant: scheme.Variant, Palette: scheme.Palette})
	if err == nil {
		err = s.updateSettings(r, func(set *store.Settings) { set.Theme = slug })
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#appearance", fmt.Sprintf("Imported %s and switched to it.", scheme.Name))
}

func (s *Server) deleteTheme(w http.ResponseWriter, r *http.Request) {
	err := s.Store(r).DeleteTheme(r.Context(), r.PathValue("slug"))
	if errors.Is(err, store.ErrNotFound) {
		site.RedirectErr(w, r, "/settings#appearance", "That theme was already deleted.")
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#appearance", "Theme deleted.")
}

// saveCustomCSS stores the user's own CSS, from the text box or, if one was
// chosen, a file, which replaces it.
func (s *Server) saveCustomCSS(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		site.RedirectErr(w, r, "/settings#css", "Couldn't read the form: "+err.Error())
		return
	}
	css := r.FormValue("custom_css")
	if file, _, err := r.FormFile("css_file"); err == nil {
		body, err := io.ReadAll(file)
		file.Close()
		if err != nil {
			site.RedirectErr(w, r, "/settings#css", "Couldn't read the file: "+err.Error())
			return
		}
		css = string(body)
	}
	css = strings.TrimSpace(strings.ReplaceAll(css, "\r\n", "\n"))
	if err := theme.CheckCSS(css); err != nil {
		site.RedirectErr(w, r, "/settings#css", capitalize(err.Error())+".")
		return
	}
	if err := s.updateSettings(r, func(set *store.Settings) { set.CustomCSS = css }); err != nil {
		s.Fail(w, err)
		return
	}
	msg := "Custom CSS applied."
	if css == "" {
		msg = "Custom CSS removed."
	}
	site.Redirect(w, r, "/settings#css", msg)
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	n, err := parseLimit(r.FormValue("max_per_section"), "stories per section")
	if err != nil {
		site.RedirectErr(w, r, "/settings", capitalize(err.Error())+".")
		return
	}
	set, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	emailTo, err := deliver.Recipient(r.FormValue("email_to"))
	if err != nil {
		site.RedirectErr(w, r, "/settings#email", capitalize(err.Error())+".")
		return
	}
	set.MaxPerSection = n
	set.SkipEmpty = r.FormValue("skip_empty") != ""
	set.EmailTo = emailTo
	if err := s.Store(r).SaveSettings(r.Context(), set); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings", "Saved.")
}

// exportConfig downloads the whole setup as a JSON file.
// exportConfig downloads the whole setup, or with ?part=settings, only the
// settings, themes, filters and fields.
func (s *Server) exportConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.Export(r.Context(), s.Store(r))
	if err != nil {
		s.Fail(w, err)
		return
	}
	name := site.Name
	if r.URL.Query().Get("part") == "settings" {
		cfg, name = cfg.SettingsOnly(), site.Name+"-settings"
	}
	var buf bytes.Buffer
	if err := config.Write(&buf, cfg); err != nil {
		s.Fail(w, err)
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
		site.RedirectErr(w, r, "/settings#config", "Choose a configuration file to import.")
		return
	} else if err != nil {
		site.RedirectErr(w, r, "/settings#config", "Couldn't read the upload: "+err.Error())
		return
	}
	defer file.Close()
	cfg, err := config.Read(file)
	if err != nil {
		site.RedirectErr(w, r, "/settings#config", "Nothing was imported. "+capitalize(err.Error())+".")
		return
	}
	before, err := s.Store(r).ListAllSources(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	res, err := config.Import(r.Context(), s.Store(r), cfg)
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.fetchAdded(r, before)
	site.RedirectWarn(w, r, "/settings#config", "Imported: "+res.String()+".", cfg.Warning())
}
