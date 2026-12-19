package panel

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/builder"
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

// themeChoice is one option in the settings page's color or CSS theme picker.
type themeChoice struct {
	Slug     string
	Name     string
	Swatches []string     // a color theme's, to show it at a glance
	CSS      template.CSS // a CSS theme's, to preview it
	Checked  bool
	Imported bool
	HasFile  bool // can be exported
}

// storyKey is one row of the story order on the settings page. The date is
// one row, whichever way it goes.
type storyKey struct {
	Key  string // store.ByPrefer, store.BySource or "date"
	Name string
	On   bool
}

// storyDate is the story order's row for a story's date.
const storyDate = "date"

// storyKeys are the story order's rows, in its order, and which way dates go.
func storyKeys(order []store.SortKey) (keys []storyKey, dates string) {
	names := map[string]string{store.ByPrefer: "Matches a prefer filter", store.BySource: "Source order", storyDate: "Date"}
	for _, k := range order {
		key := k.Key
		if key == store.NewestFirst || key == store.OldestFirst {
			key, dates = storyDate, k.Key
		}
		keys = append(keys, storyKey{key, names[key], k.On})
	}
	return keys, dates
}

// storyDates are the choices for which way the story order's date goes.
var storyDates = []site.Choice{{Value: store.NewestFirst, Name: "Newest first"}, {Value: store.OldestFirst, Name: "Oldest first"}}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	set, themes, err := s.Appearance(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	choices := []themeChoice{{Slug: theme.Auto, Name: "Automatic",
		Swatches: []string{theme.Light.Colors.Paper, theme.Light.Colors.Ink, theme.Dark.Colors.Paper, theme.Dark.Colors.Ink}}}
	for _, t := range append(theme.BuiltIns[:len(theme.BuiltIns):len(theme.BuiltIns)], themes...) {
		choices = append(choices, themeChoice{Slug: t.Slug, Name: t.Name, Swatches: t.Swatches(), Imported: !t.BuiltIn, HasFile: true})
	}
	// An unknown choice (such as a deleted theme) shows as "Automatic", which it acts as.
	if _, ok := theme.Find(set.Theme, themes); !ok {
		set.Theme = theme.Auto
	}
	for i := range choices {
		choices[i].Checked = choices[i].Slug == set.Theme
	}
	designs, err := s.Designs(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	// An unknown choice (such as a deleted design) shows as "Plain", which it acts as.
	if _, ok := theme.FindDesign(set.Design, designs); !ok {
		set.Design = theme.Plain.Slug
	}
	var designChoices []themeChoice
	for _, d := range append(theme.BuiltInDesigns[:len(theme.BuiltInDesigns):len(theme.BuiltInDesigns)], designs...) {
		designChoices = append(designChoices, themeChoice{Slug: d.Slug, Name: d.Name, CSS: template.CSS(site.SafeCSS(d.CSS)),
			Checked: d.Slug == set.Design, Imported: !d.BuiltIn, HasFile: true})
	}
	pins, err := s.Store(r).PinnedFeeds(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	homes := site.HomeChoices(pins)
	// A home that's no longer a choice (a feed since deleted) shows as "Editions", which it acts as.
	if _, ok := site.ChoiceName(homes, set.Home); !ok {
		set.Home = store.DefaultSettings.Home
	}
	confirming, err := deliver.Confirming(r.Context(), s.Store(r))
	if err != nil {
		s.Fail(w, err)
		return
	}
	keys, dates := storyKeys(set.StoryOrder)
	data := struct {
		store.Settings
		StoryKeys     []storyKey
		StoryDate     string // which way the story order's date goes
		StoryDates    []site.Choice
		Confirming    string // the address waiting for its code, if any
		Themes        []themeChoice
		Designs       []themeChoice
		PreviewCSS    template.CSS
		HomePages     []site.Choice
		HelpChoices   []site.Choice
		DateOrders    []site.Choice
		Clocks        []site.Choice
		SavedPlaces   []site.Choice
		PickFolders   []site.Choice
		ItemActions   []site.Choice
		HandleChoices []site.Choice
		Backdrops     []site.Choice
	}{set, keys, dates, storyDates, confirming, choices, designChoices, template.CSS(theme.PreviewCSS(themes)), homes, site.HelpChoices, site.DateOrders, site.Clocks,
		site.SavedPlaces, site.PickFolders, site.ItemActions, site.HandleChoices, site.Backdrops}
	s.render(w, r, "settings", site.Page{Title: "Settings", Nav: "settings", Data: data})
}

// accountPage shows the account's login, two-factor login and backups.
func (s *Server) accountPage(w http.ResponseWriter, r *http.Request) {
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
	// A suspended account can't reach its feeds' pages, so its feeds'
	// OPML downloads are here instead.
	var feeds []store.Feed
	if account.Suspended {
		if feeds, err = s.Store(r).ListFeeds(r.Context()); err != nil {
			s.Fail(w, err)
			return
		}
	}
	data := struct {
		Account     string       // the email the account logs in with
		TwoFactor   bool         // whether logging in to it needs a code
		BackupCodes int          // how many backup codes it has left
		Suspended   bool         // whether it's suspended
		Feeds       []store.Feed // its feeds, to download as OPML, while it's suspended
	}{account.Email, account.TwoFactor, backupCodes, account.Suspended, feeds}
	s.render(w, r, "account", site.Page{Title: "Account", Nav: "account", Private: true, Data: data})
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
		site.RedirectErr(w, r, "/settings#appearance", "That isn't a theme Paperwait can use: "+err.Error()+".")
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

// exportTheme downloads a color theme as a Base16 scheme: an imported one's
// own, or the nearest to a built-in one.
func (s *Server) exportTheme(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var scheme theme.Scheme
	if t, ok := theme.Find(slug, nil); ok {
		scheme = t.Scheme()
	} else {
		stored, err := s.Store(r).ListThemes(r.Context())
		if err != nil {
			s.Fail(w, err)
			return
		}
		i := slices.IndexFunc(stored, func(t store.Theme) bool { return t.Slug == slug })
		if i < 0 {
			site.RedirectErr(w, r, "/settings#appearance", "That theme no longer exists.")
			return
		}
		t := stored[i]
		scheme = theme.Scheme{Name: t.Name, Author: t.Author, Variant: t.Variant, Palette: t.Palette}
	}
	file, err := scheme.File()
	if err != nil {
		s.Fail(w, err)
		return
	}
	sendFile(w, "application/yaml", scheme.Name+".yaml", file)
}

// exportDesign downloads a CSS theme as it was imported, a built-in one's
// CSS, or for "Plain", a file to start one from.
func (s *Server) exportDesign(w http.ResponseWriter, r *http.Request) {
	d, ok := theme.FindDesign(r.PathValue("slug"), nil)
	if !ok {
		stored, err := s.Store(r).GetDesign(r.Context(), r.PathValue("slug"))
		if errors.Is(err, store.ErrNotFound) {
			site.RedirectErr(w, r, "/settings#design", "That CSS theme no longer exists.")
			return
		} else if err != nil {
			s.Fail(w, err)
			return
		}
		d = site.DesignFrom(stored)
	}
	sendFile(w, "text/css; charset=utf-8", d.Name+".css", []byte(d.File()))
}

// sendFile has the browser download data as a file called name.
func sendFile(w http.ResponseWriter, contentType, name string, data []byte) {
	name = strings.NewReplacer("/", "-", "\\", "-").Replace(name)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Write(data)
}

// importDesign adds a .css file as a CSS theme and switches to it.
// Importing one with the same name again replaces it.
func (s *Server) importDesign(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	file, header, err := r.FormFile("design")
	if errors.Is(err, http.ErrMissingFile) {
		site.RedirectErr(w, r, "/settings#design", "Choose a CSS theme file to import.")
		return
	} else if err != nil {
		site.RedirectErr(w, r, "/settings#design", "Couldn't read the upload: "+err.Error())
		return
	}
	defer file.Close()
	body, err := io.ReadAll(file)
	if err != nil {
		site.RedirectErr(w, r, "/settings#design", "Couldn't read the upload: "+err.Error())
		return
	}
	d, err := theme.ParseDesign(string(body), header.Filename)
	if err != nil {
		site.RedirectErr(w, r, "/settings#design", "That isn't a CSS theme Paperwait can use: "+err.Error()+".")
		return
	}
	slug := theme.DesignSlugFor(d.Name)
	err = s.Store(r).SaveDesign(r.Context(), store.Design{Slug: slug, Name: d.Name, Author: d.Author, CSS: d.CSS})
	if err == nil {
		err = s.updateSettings(r, func(set *store.Settings) { set.Design = slug })
	}
	if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#design", fmt.Sprintf("Imported %s and switched to it.", d.Name))
}

func (s *Server) deleteDesign(w http.ResponseWriter, r *http.Request) {
	err := s.Store(r).DeleteDesign(r.Context(), r.PathValue("slug"))
	if errors.Is(err, store.ErrNotFound) {
		site.RedirectErr(w, r, "/settings#design", "That CSS theme was already deleted.")
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#design", "CSS theme deleted.")
}

// saveSettings applies the settings page's form. Every setting it sends is
// checked first, so if any is wrong, nothing changes; one it leaves out stays
// as it is.
func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	fail := func(anchor, msg string) { site.RedirectErr(w, r, "/settings#"+anchor, msg) }
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(maxUpload); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		fail("appearance", "Couldn't read the form: "+err.Error())
		return
	}
	set, themes, err := s.Appearance(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	pins, err := s.Store(r).PinnedFeeds(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if r.Form.Has("theme") {
		slug := r.FormValue("theme")
		if _, ok := theme.Find(slug, themes); !ok && slug != theme.Auto {
			fail("appearance", "That theme no longer exists.")
			return
		}
		set.Theme = slug
	}
	if r.Form.Has("design") {
		slug := r.FormValue("design")
		if _, builtIn := theme.FindDesign(slug, nil); !builtIn {
			if _, err := s.Store(r).GetDesign(r.Context(), slug); errors.Is(err, store.ErrNotFound) {
				fail("design", "That CSS theme no longer exists.")
				return
			} else if err != nil {
				s.Fail(w, err)
				return
			}
		}
		set.Design = slug
	}
	for _, c := range []struct {
		field   string
		choices []site.Choice
		to      *string
		anchor  string // where on the page the setting is
		problem string
	}{
		{"home", site.HomeChoices(pins), &set.Home, "home", `Choose "Editions", "Saved", "Feeds", "Filters", "Settings" or a pinned feed.`},
		{"help", site.HelpChoices, &set.Help, "help", `Choose "Show" or "Hide".`},
		{"backdrop", site.Backdrops, &set.Backdrop, "backdrop", `Choose "Off", "Blur" or "Dim".`},
		{"date_order", site.DateOrders, &set.DateOrder, "dates", "Choose Month first, Day first or Year first."},
		{"clock", site.Clocks, &set.Clock, "times", "Choose 12-hour or 24-hour."},
		{"new_saved", site.SavedPlaces, &set.NewSaved, "saved", `Choose "Top" or "Bottom".`},
		{"pick_folder", site.PickFolders, &set.PickFolder, "saved", `Choose "On" or "Off" for choosing a folder when saving.`},
		{"handles", site.HandleChoices, &set.Handles, "actions", `Choose "Show" or "Hide" for drag handles.`},
	} {
		if !r.Form.Has(c.field) {
			continue
		}
		v := r.FormValue(c.field)
		if _, ok := site.ChoiceName(c.choices, v); !ok {
			fail(c.anchor, c.problem)
			return
		}
		*c.to = v
	}
	if r.Form.Has("timezone") {
		tz := strings.TrimSpace(r.FormValue("timezone"))
		if err := builder.CheckTimezone(tz); err != nil {
			fail("timezone", capitalize(err.Error())+".")
			return
		}
		set.Timezone = tz
	}
	var confirm string // a new address, to be confirmed before it's used
	if r.Form.Has("email_to") {
		emailTo, err := deliver.Recipient(r.FormValue("email_to"))
		if err != nil {
			fail("email", capitalize(err.Error())+".")
			return
		}
		if emailTo == "" {
			set.EmailTo = ""
		} else if emailTo != set.EmailTo {
			confirm = emailTo
		}
	}
	if r.Form.Has("pinned") {
		set.Pinned = site.PinnedOnly(r.Form["pinned"])
	}
	if r.Form.Has("story_order") {
		on := map[string]bool{}
		for _, k := range r.Form["story_on"] {
			on[k] = true
		}
		var keys []string
		for _, k := range r.Form["story_order"] {
			name := k
			if k == storyDate {
				name = r.FormValue("story_date")
			}
			if !on[k] {
				name = "-" + name
			}
			keys = append(keys, name)
		}
		order, err := store.ParseStoryOrder(keys)
		if err != nil {
			fail("stories", `Choose "Matches a prefer filter", "Source order" and "Date", each once, and "Newest first" or "Oldest first".`)
			return
		}
		set.StoryOrder = order
	}
	// Sent before saving, so if it can't be, nothing changes.
	if confirm != "" {
		err := s.Deliver.SendCode(r.Context(), s.Store(r), confirm)
		if errors.Is(err, deliver.ErrNoEmail) {
			fail("email", "Sending email isn't set up on the server, so a new address can't be confirmed.")
			return
		} else if err != nil {
			if notYet := deliver.CodeError(""); !errors.As(err, &notYet) {
				s.Log.Error("sending a code to confirm an address", "account", site.AccountOf(r.Context()), "err", err)
			}
			fail("email", capitalize(err.Error())+".")
			return
		}
	}
	if err := s.Store(r).SaveSettings(r.Context(), set); err != nil {
		s.Fail(w, err)
		return
	}
	if confirm != "" {
		site.Redirect(w, r, "/settings#email", "Settings applied. To have editions emailed to "+confirm+
			", enter the code just sent there.")
		return
	}
	site.Redirect(w, r, "/settings", "Settings applied.")
}

// confirmEmail has editions emailed to the address saveSettings sent a code
// to, given the code.
func (s *Server) confirmEmail(w http.ResponseWriter, r *http.Request) {
	address, err := deliver.Confirm(r.Context(), s.Store(r), r.FormValue("code"))
	if wrong := deliver.CodeError(""); errors.As(err, &wrong) {
		site.RedirectErr(w, r, "/settings#email", capitalize(err.Error())+".")
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/settings#email", "Editions are now emailed to "+address+".")
}

// exportConfig downloads the whole setup, or with ?part=settings, only the
// settings, themes, filters and fields.
func (s *Server) exportConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.Export(r.Context(), s.Store(r))
	if err != nil {
		s.Fail(w, err)
		return
	}
	name := "paperwait"
	if r.URL.Query().Get("part") == "settings" {
		cfg, name = cfg.SettingsOnly(), "paperwait-settings"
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
		site.RedirectErr(w, r, "/account#config", "Choose a configuration file to import.")
		return
	} else if err != nil {
		site.RedirectErr(w, r, "/account#config", "Couldn't read the upload: "+err.Error())
		return
	}
	defer file.Close()
	cfg, err := config.Read(file)
	if err != nil {
		site.RedirectErr(w, r, "/account#config", "Nothing was imported. "+capitalize(err.Error())+".")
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
	site.RedirectWarn(w, r, "/account#config", "Imported: "+res.String()+".", cfg.Warning())
}
