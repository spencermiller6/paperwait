package theme

import (
	_ "embed"
	"errors"
	"path"
	"regexp"
	"strings"

	"paperwait/internal/textutil"
)

// A Design is what the UI calls a CSS theme: a stylesheet added after the
// UI's own and the color theme, so it can restyle anything: shape and depth
// (the --radius and --shadow variables), fonts, and colors too. Slug
// identifies it in settings.
type Design struct {
	Slug    string
	Name    string
	Author  string
	CSS     string
	BuiltIn bool
}

var (
	//go:embed designs/rounded.css
	roundedCSS string
	//go:embed designs/newspaper.css
	newspaperCSS string
)

// starter is what "Plain", with no CSS of its own, is exported as: a file
// setting the variables to their defaults, to start a theme from.
//
//go:embed designs/plain.css
var starter string

var (
	// Plain is the UI's own look, flat and square, with nothing added.
	Plain = Design{Slug: "plain", Name: "Plain", BuiltIn: true}
	// Rounded rounds the corners and lifts the sheet, menus and buttons off the
	// page. It was called Soft, and its slug still is, as settings and backups
	// hold it.
	Rounded = builtInDesign(roundedCSS, "soft")
	// Newspaper sets the pages like newsprint: bold headlines, a paper
	// grain, and a newspaper's rules and ornaments.
	Newspaper      = builtInDesign(newspaperCSS, "newspaper")
	BuiltInDesigns = []Design{Plain, Rounded, Newspaper}
)

// builtInDesign reads one of the designs shipped in designs/.
func builtInDesign(css, slug string) Design {
	d, err := ParseDesign(css, slug+".css")
	if err != nil {
		panic("the " + slug + " design: " + err.Error())
	}
	d.Slug, d.BuiltIn = slug, true
	return d
}

// File is the design as a .css file, as it was imported.
func (d Design) File() string {
	if d.CSS == "" {
		return starter
	}
	return d.CSS + "\n"
}

// FindDesign returns the design with slug, from the built-ins or others.
func FindDesign(slug string, others []Design) (Design, bool) {
	for _, d := range append(BuiltInDesigns[:len(BuiltInDesigns):len(BuiltInDesigns)], others...) {
		if d.Slug == slug {
			return d, true
		}
	}
	return Design{}, false
}

// DesignSlugFor names an imported design, keeping clear of the built-in ones.
func DesignSlugFor(name string) string {
	slug := textutil.Slug(name)
	if _, builtIn := FindDesign(slug, nil); builtIn {
		slug += "-imported"
	}
	return slug
}

// userStyle is a UserCSS metadata block, as Stylus and other user style
// managers write it: /* ==UserStyle== @name … @author … ==/UserStyle== */.
var userStyle = regexp.MustCompile(`(?s)/\*\s*==UserStyle==(.*?)==/UserStyle==\s*\*/`)

// ParseDesign reads a CSS theme's stylesheet. Its name and author come
// from a UserCSS metadata block if it has one; without a name, the file's
// name is used. The stylesheet is kept as it is, metadata and all, so it can
// be exported again unchanged.
func ParseDesign(css, fileName string) (Design, error) {
	css = strings.TrimSpace(strings.ReplaceAll(css, "\r\n", "\n"))
	if css == "" {
		return Design{}, errors.New("the file is empty")
	}
	d := Design{CSS: css}
	if m := userStyle.FindStringSubmatch(css); m != nil {
		for _, line := range strings.Split(m[1], "\n") {
			key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch key {
			case "@name":
				d.Name = strings.TrimSpace(value)
			case "@author":
				d.Author = strings.TrimSpace(value)
			}
		}
	}
	if d.Name == "" {
		d.Name = strings.TrimSpace(strings.TrimSuffix(path.Base(fileName), path.Ext(fileName)))
	}
	if d.Name == "" || d.Name == "." || d.Name == "/" {
		return Design{}, errors.New("the theme has no name: give it one with @name in a ==UserStyle== block")
	}
	if err := CheckDesign(css); err != nil {
		return Design{}, err
	}
	return d, nil
}

// maxDesign is the largest a CSS theme can be: room for a font or two in it.
const maxDesign = 1 << 20

// CheckDesign rejects a CSS theme that's too big, or would end its <style>
// element early. It doesn't look for anything that loads from another site:
// the pages' Content-Security-Policy keeps the browser from loading it.
func CheckDesign(css string) error {
	if len(css) > maxDesign {
		return errors.New("the CSS is over 1 MB")
	}
	if strings.Contains(strings.ToLower(css), "</style") {
		return errors.New("the CSS can't contain </style>")
	}
	return nil
}
