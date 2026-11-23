// Package theme defines the web UI's colour themes: the built-in ones, and
// ones made from Base16 or Base24 colour schemes (https://github.com/tinted-theming),
// a common format with hundreds of ready-made schemes. A theme sets CSS
// variables that the UI's stylesheet uses for every colour.
package theme

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"paperwait/internal/textutil"
)

// Colors are the UI's colour variables, each a "#rrggbb" value.
type Colors struct {
	Dark        bool   // so the browser draws its own controls and scrollbars to match
	Page        string // behind the paper
	Paper       string // the main background
	Ink         string // text and strong rules
	Text2       string // labels and headings
	Text3       string // subtitles
	Muted       string // hints and details
	Faint       string // the faintest text, such as drag handles
	Rule        string // light dividers
	Rule2       string // borders around the paper and nested sections
	Field       string // inside inputs
	FieldBorder string
	Tint        string // panels, and a row being dragged
	Link        string
	Primary     string // main buttons and chosen options
	OnPrimary   string // text on Primary
	Danger      string // errors and deleting
	Ok          string // confirmations
	Focus       string // keyboard focus outlines
}

// A Theme is a named set of colours. Slug identifies it in settings.
type Theme struct {
	Slug    string
	Name    string
	Author  string
	Colors  Colors
	BuiltIn bool
}

// Auto follows the system: Light, or Dark when it prefers dark.
const Auto = "auto"

var (
	Light = Theme{Slug: "light", Name: "Light", BuiltIn: true, Colors: Colors{
		Page: "#f4f1ea", Paper: "#fffdf8", Ink: "#1a1a1a", Text2: "#333333", Text3: "#555555",
		Muted: "#777777", Faint: "#aaaaaa", Rule: "#e2ddd0", Rule2: "#d8d2c4", Field: "#ffffff",
		FieldBorder: "#c9c2b2", Tint: "#f6f2e8", Link: "#1a1a1a", Primary: "#1a1a1a", OnPrimary: "#fffdf8",
		Danger: "#a3341f", Ok: "#5b7f2b", Focus: "#5b7f2b",
	}}
	Dark = Theme{Slug: "dark", Name: "Dark", BuiltIn: true, Colors: Colors{Dark: true,
		Page: "#141311", Paper: "#1e1c19", Ink: "#ece6da", Text2: "#d9d2c5", Text3: "#b8b0a2",
		Muted: "#999183", Faint: "#6d675d", Rule: "#33302b", Rule2: "#3e3a34", Field: "#171614",
		FieldBorder: "#4d4840", Tint: "#292622", Link: "#ece6da", Primary: "#ece6da", OnPrimary: "#1e1c19",
		Danger: "#e2785f", Ok: "#9dc46b", Focus: "#9dc46b",
	}}
	// Dracula uses the official palette (https://draculatheme.com/contribute),
	// which the Base16 version of it doesn't follow closely.
	Dracula = Theme{Slug: "dracula", Name: "Dracula", Author: "Zeno Rocha", BuiltIn: true, Colors: Colors{Dark: true,
		Page: "#21222c", Paper: "#282a36", Ink: "#f8f8f2", Text2: "#f8f8f2", Text3: "#d6d7e0",
		Muted: "#a3aac8", Faint: "#6272a4", Rule: "#44475a", Rule2: "#44475a", Field: "#21222c",
		FieldBorder: "#6272a4", Tint: "#343746", Link: "#8be9fd", Primary: "#bd93f9", OnPrimary: "#282a36",
		Danger: "#ff5555", Ok: "#50fa7b", Focus: "#bd93f9",
	}}
	BuiltIns = []Theme{Light, Dark, Dracula}
)

// Find returns the theme with slug, from the built-ins or others.
func Find(slug string, others []Theme) (Theme, bool) {
	for _, t := range append(BuiltIns[:len(BuiltIns):len(BuiltIns)], others...) {
		if t.Slug == slug {
			return t, true
		}
	}
	return Theme{}, false
}

// SlugFor names an imported theme, keeping clear of the built-in ones.
func SlugFor(name string) string {
	slug := textutil.Slug(name)
	if slug == "" {
		slug = "theme"
	}
	if _, builtIn := Find(slug, nil); builtIn || slug == Auto {
		slug += "-imported"
	}
	return slug
}

// CheckCSS rejects custom CSS that would end its <style> element early.
func CheckCSS(css string) error {
	if strings.Contains(strings.ToLower(css), "</style") {
		return errors.New("the CSS can't contain </style>")
	}
	return nil
}

// declarations writes the colours as CSS custom properties.
func (c Colors) declarations() string {
	scheme := "light"
	if c.Dark {
		scheme = "dark"
	}
	vars := []struct{ name, value string }{
		{"page", c.Page}, {"paper", c.Paper}, {"ink", c.Ink}, {"text-2", c.Text2}, {"text-3", c.Text3},
		{"muted", c.Muted}, {"faint", c.Faint}, {"rule", c.Rule}, {"rule-2", c.Rule2}, {"field", c.Field},
		{"field-border", c.FieldBorder}, {"tint", c.Tint}, {"link", c.Link}, {"primary", c.Primary},
		{"on-primary", c.OnPrimary}, {"danger", c.Danger}, {"ok", c.Ok}, {"focus", c.Focus},
	}
	var b strings.Builder
	b.WriteString("color-scheme: " + scheme + ";")
	for _, v := range vars {
		fmt.Fprintf(&b, " --%s: %s;", v.name, v.value)
	}
	return b.String()
}

// rule writes selector's colours for theme slug; Auto (or a slug that isn't
// found) is Light, switching to Dark when the system prefers dark.
func rule(selector, slug string, others []Theme) string {
	if t, ok := Find(slug, others); ok {
		return fmt.Sprintf("%s { %s }\n", selector, t.Colors.declarations())
	}
	return fmt.Sprintf("%s { %s }\n@media (prefers-color-scheme: dark) { %s { %s } }\n",
		selector, Light.Colors.declarations(), selector, Dark.Colors.declarations())
}

// CSS is the stylesheet for the chosen theme. Every value in it is a
// validated hex colour, so it's safe to put in a <style> element.
func CSS(slug string, others []Theme) string { return rule(":root", slug, others) }

// PreviewCSS lets a page show any theme by setting data-preview on <html>,
// which outranks the chosen theme's plain :root.
func PreviewCSS(others []Theme) string {
	var b strings.Builder
	b.WriteString(rule(`:root[data-preview="auto"]`, Auto, others))
	for _, t := range append(BuiltIns[:len(BuiltIns):len(BuiltIns)], others...) {
		b.WriteString(rule(fmt.Sprintf(`:root[data-preview=%q]`, t.Slug), t.Slug, others))
	}
	return b.String()
}

// ---- Base16 / Base24 ----

// A Scheme is a Base16 colour scheme; Base24 schemes are read too, using
// their first 16 colours.
type Scheme struct {
	Name    string
	Author  string
	Variant string            // "light" or "dark"
	Palette map[string]string // base00 to base0F, as "#rrggbb"
}

// PaletteKeys are the Base16 colours, in order.
var PaletteKeys = func() []string {
	var keys []string
	for i := 0; i < 16; i++ {
		keys = append(keys, fmt.Sprintf("base%02X", i))
	}
	return keys
}()

// Check normalises the scheme's colours to "#rrggbb" and reports anything
// missing or malformed, and fills in Variant from the background if unset.
func (s *Scheme) Check() error {
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		return fmt.Errorf("the scheme has no name")
	}
	var problems []string
	palette := map[string]string{}
	for _, key := range PaletteKeys {
		raw, ok := s.Palette[key]
		if !ok {
			// Some files use lower case: base0a.
			raw, ok = s.Palette[strings.ToLower(key)]
		}
		if !ok {
			problems = append(problems, key+" is missing")
			continue
		}
		hex, err := normalHex(raw)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s %v", key, err))
			continue
		}
		palette[key] = hex
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	s.Palette = palette
	switch s.Variant = strings.ToLower(strings.TrimSpace(s.Variant)); s.Variant {
	case "light", "dark":
	default:
		s.Variant = "light"
		if luminance(palette["base00"]) < 0.5 {
			s.Variant = "dark"
		}
	}
	return nil
}

// normalHex accepts "#rrggbb", "rrggbb" or "#rgb" and returns "#rrggbb".
func normalHex(s string) (string, error) {
	h := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "#"))
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	if len(h) != 6 {
		return "", fmt.Errorf("%q isn't a hex colour", s)
	}
	if _, err := strconv.ParseUint(h, 16, 32); err != nil {
		return "", fmt.Errorf("%q isn't a hex colour", s)
	}
	return "#" + h, nil
}

func rgb(hex string) (r, g, b float64) {
	n, _ := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	return float64(n >> 16 & 0xff), float64(n >> 8 & 0xff), float64(n & 0xff)
}

func luminance(hex string) float64 {
	r, g, b := rgb(hex)
	return (0.2126*r + 0.7152*g + 0.0722*b) / 255
}

// mix blends a towards b by t (0 is a, 1 is b).
func mix(a, b string, t float64) string {
	ar, ag, ab := rgb(a)
	br, bg, bb := rgb(b)
	ch := func(x, y float64) int { return int(x + (y-x)*t + 0.5) }
	return fmt.Sprintf("#%02x%02x%02x", ch(ar, br), ch(ag, bg), ch(ab, bb))
}

// Theme turns a checked scheme into a theme, using the roles Base16 gives
// its colours: base00 background, base01 a lighter one, base02 selection,
// base03 comments, base05 text, base08 red, base0B green, base0D blue.
func (s Scheme) Theme(slug string) Theme {
	p := s.Palette
	return Theme{Slug: slug, Name: s.Name, Author: s.Author, Colors: Colors{
		Dark:        s.Variant == "dark",
		Page:        p["base01"],
		Paper:       p["base00"],
		Ink:         p["base05"],
		Text2:       p["base05"],
		Text3:       mix(p["base05"], p["base03"], 0.35),
		Muted:       mix(p["base05"], p["base03"], 0.6),
		Faint:       p["base03"],
		Rule:        p["base02"],
		Rule2:       mix(p["base02"], p["base03"], 0.3),
		Field:       p["base00"],
		FieldBorder: p["base03"],
		Tint:        p["base01"],
		Link:        p["base0D"],
		Primary:     p["base0D"],
		OnPrimary:   p["base00"],
		Danger:      p["base08"],
		Ok:          p["base0B"],
		Focus:       p["base0D"],
	}}
}

// Swatches are a few of a theme's colours, to show it at a glance.
func (t Theme) Swatches() []string {
	c := t.Colors
	return []string{c.Paper, c.Ink, c.Primary, c.Link, c.Danger, c.Ok}
}

// SortByName orders themes by name, ignoring case.
func SortByName(ts []Theme) {
	sort.SliceStable(ts, func(i, j int) bool { return strings.ToLower(ts[i].Name) < strings.ToLower(ts[j].Name) })
}
