package theme

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The older layout, with unquoted colors that look like numbers.
const oldLayout = `scheme: "Zeros"
author: "Someone"
base00: 000000
base01: "111111"
base02: "222222"
base03: "333333"
base04: "444444"
base05: "eeeeee"
base06: "666666"
base07: "777777"
base08: "ff0000"
base09: "999999"
base0A: "aaaaaa"
base0B: "00ff00"
base0C: "cccccc"
base0D: "0000ff"
base0E: "eeeeee"
base0F: "ffffff"
`

// The current layout (Base24 here), with an explicit variant.
const newLayout = `system: "base24"
name: "Paper White"
author: "Me"
variant: "light" # comment
palette:
  base00: "#FFFFFF"
  base01: "#f0f0f0"
  base02: "#dddddd"
  base03: "#999999"
  base04: "#777777"
  base05: "#222222"
  base06: "#111111"
  base07: "#000000"
  base08: "#c00"
  base09: "#999999"
  base0a: "#aaaaaa"
  base0B: "#008800"
  base0C: "#cccccc"
  base0D: "#0055cc"
  base0E: "#eeeeee"
  base0F: "#ffffff"
  base10: "#ffffff"
  base17: "#123456"
`

func TestParseScheme(t *testing.T) {
	s, err := ParseScheme(strings.NewReader(oldLayout))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Zeros" || s.Author != "Someone" || s.Variant != "dark" || s.Palette["base00"] != "#000000" || len(s.Palette) != 16 {
		t.Errorf("old layout: %+v", s)
	}
	th := s.Theme("zeros")
	if c := th.Colors; !c.Dark || c.Paper != "#000000" || c.Page != "#111111" || c.Ink != "#eeeeee" ||
		c.Danger != "#ff0000" || c.Ok != "#00ff00" || c.Primary != "#0000ff" || c.Muted != "#7e7e7e" {
		t.Errorf("mapped: %+v", c)
	}

	s, err = ParseScheme(strings.NewReader(newLayout))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Paper White" || s.Variant != "light" || s.Palette["base00"] != "#ffffff" ||
		s.Palette["base08"] != "#cc0000" || s.Palette["base0A"] != "#aaaaaa" || len(s.Palette) != 16 {
		t.Errorf("new layout: %+v", s)
	}
}

func TestParseSchemeRejects(t *testing.T) {
	for _, tt := range []struct{ file, want string }{
		{"not: [valid", "not a YAML file"},
		{"- a\n- b", "not a Base16 or Base24 scheme"},
		{`system: "base17"` + "\nname: x", "base17 scheme"},
		{strings.Replace(oldLayout, `scheme: "Zeros"`, "", 1), "no name"},
		{strings.Replace(strings.Replace(oldLayout, `base0F: "ffffff"`, "", 1), `base03: "333333"`, `base03: "33"`, 1),
			`base03 "33" isn't a hex color; base0F is missing`},
		{strings.Replace(oldLayout, `"ff0000"`, `"red; } body { x"`, 1), `base08 "red; } body { x" isn't a hex color`},
	} {
		if _, err := ParseScheme(strings.NewReader(tt.file)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%.30q: error %v, want %q", tt.file, err, tt.want)
		}
	}
}

func TestCSS(t *testing.T) {
	s, _ := ParseScheme(strings.NewReader(oldLayout))
	others := []Theme{s.Theme("zeros")}

	css := CSS("dracula", others)
	if !strings.HasPrefix(css, ":root { color-scheme: dark; --page: #21222c;") || strings.Contains(css, "@media") {
		t.Errorf("dracula: %s", css)
	}
	if css := CSS("zeros", others); !strings.Contains(css, "--paper: #000000;") {
		t.Errorf("imported: %s", css)
	}
	// Auto, and anything unknown, follow the system.
	for _, slug := range []string{Auto, "deleted-theme"} {
		css := CSS(slug, others)
		if !strings.Contains(css, ":root { color-scheme: light; --page: #f4f1ea;") ||
			!strings.Contains(css, "@media (prefers-color-scheme: dark) { :root { color-scheme: dark; --page: #141311;") {
			t.Errorf("%s: %s", slug, css)
		}
	}
	preview := PreviewCSS(others)
	for _, want := range []string{`:root[data-preview="auto"]`, `:root[data-preview="light"]`, `:root[data-preview="zeros"] { color-scheme: dark;`} {
		if !strings.Contains(preview, want) {
			t.Errorf("preview should contain %s", want)
		}
	}
	// Every built-in sets every color.
	for _, th := range BuiltIns {
		if decl := th.Colors.declarations(); strings.Contains(decl, ": ;") || strings.Count(decl, "#") != 18 {
			t.Errorf("%s is missing colors: %s", th.Name, decl)
		}
	}
}

func TestSchemeFile(t *testing.T) {
	// A scheme reads back the same, whatever its name.
	palette := map[string]string{}
	for i, key := range PaletteKeys {
		palette[key] = fmt.Sprintf("#%06d", i)
	}
	want := Scheme{Name: `Odd: "name" #1`, Author: "A <a@example.com>", Variant: "dark", Palette: palette}
	file, err := want.File()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseScheme(bytes.NewReader(file)); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("read back %+v (%v) from:\n%s", got, err, file)
	}
	// A built-in theme's keeps its main colors.
	for _, b := range BuiltIns {
		file, err := b.Scheme().File()
		if err != nil {
			t.Fatal(err)
		}
		s, err := ParseScheme(bytes.NewReader(file))
		if err != nil {
			t.Errorf("%s: %v", b.Name, err)
			continue
		}
		got, c := s.Theme(b.Slug).Colors, b.Colors
		if got.Dark != c.Dark || got.Page != c.Page || got.Paper != c.Paper || got.Ink != c.Ink || got.Primary != c.Primary ||
			got.Danger != c.Danger || got.Ok != c.Ok || got.Rule != c.Rule {
			t.Errorf("%s came back as %+v", b.Name, got)
		}
	}
}
