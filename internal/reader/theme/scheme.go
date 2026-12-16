package theme

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// ParseScheme reads a Base16 or Base24 scheme file in either of its layouts:
// the current one, with a "name" and the colors under "palette", or the
// older one, with a "scheme" name and the colors at the top level.
//
// Colors are read as written, since an unquoted one like 000000 would
// otherwise turn into a number and lose its zeros.
func ParseScheme(r io.Reader) (Scheme, error) {
	var doc yaml.Node
	if err := yaml.NewDecoder(r).Decode(&doc); err != nil {
		return Scheme{}, fmt.Errorf("not a YAML file: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return Scheme{}, errors.New("not a Base16 or Base24 scheme")
	}
	s := Scheme{Palette: map[string]string{}}
	system := ""
	top := doc.Content[0].Content
	for i := 0; i+1 < len(top); i += 2 {
		key, val := top[i].Value, top[i+1]
		lower := strings.ToLower(key)
		switch {
		case lower == "palette" && val.Kind == yaml.MappingNode:
			for j := 0; j+1 < len(val.Content); j += 2 {
				s.Palette[val.Content[j].Value] = val.Content[j+1].Value
			}
		case val.Kind != yaml.ScalarNode:
		case lower == "name" || lower == "scheme":
			s.Name = val.Value
		case lower == "author":
			s.Author = val.Value
		case lower == "variant":
			s.Variant = val.Value
		case lower == "system":
			system = strings.ToLower(val.Value)
		case strings.HasPrefix(lower, "base"):
			s.Palette[key] = val.Value
		}
	}
	if system != "" && system != "base16" && system != "base24" {
		return Scheme{}, fmt.Errorf("this is a %s scheme; only Base16 and Base24 are supported", system)
	}
	if err := s.Check(); err != nil {
		return Scheme{}, err
	}
	return s, nil
}

// File is the scheme as a Base16 .yaml file, which ParseScheme reads back.
func (s Scheme) File() ([]byte, error) {
	palette := yaml.Node{Kind: yaml.MappingNode}
	for _, key := range PaletteKeys {
		palette.Content = append(palette.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key},
			&yaml.Node{Kind: yaml.ScalarNode, Style: yaml.DoubleQuotedStyle, Value: s.Palette[key]})
	}
	return yaml.Marshal(struct {
		System  string
		Name    string
		Author  string `yaml:",omitempty"`
		Variant string
		Palette *yaml.Node
	}{"base16", s.Name, s.Author, s.Variant, &palette})
}

// Scheme is the nearest Base16 scheme to a built-in theme, which has more
// shades than one can hold: the other way round from Scheme.Theme, with the
// colors it doesn't use filled in from the nearest that it does.
func (t Theme) Scheme() Scheme {
	c := t.Colors
	s := Scheme{Name: t.Name, Author: t.Author, Variant: "light", Palette: map[string]string{
		"base00": c.Paper, "base01": c.Page, "base02": c.Rule, "base03": c.Faint,
		"base04": c.Muted, "base05": c.Ink, "base06": c.Ink, "base07": c.Ink,
		"base08": c.Danger, "base09": c.Danger, "base0A": c.Ok, "base0B": c.Ok,
		"base0C": c.Link, "base0D": c.Primary, "base0E": c.Link, "base0F": c.Danger,
	}}
	if c.Dark {
		s.Variant = "dark"
	}
	return s
}
