package theme

import (
	_ "embed"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"paperwait/internal/textutil"
)

// A Design is a design theme: a stylesheet added after the UI's own, setting
// its shape and depth (the --radius and --shadow variables), its fonts, and
// anything else but its colors, which are the color theme's. Slug
// identifies it in settings.
type Design struct {
	Slug        string
	Name        string
	Author      string
	Description string // for a built-in one, what it looks like
	CSS         string
	BuiltIn     bool
}

//go:embed designs/soft.css
var softCSS string

var (
	// Plain is the UI's own look, flat and square, with nothing added.
	Plain = Design{Slug: "plain", Name: "Plain", Description: "Flat and square, like a printed page", BuiltIn: true}
	// Soft rounds the corners and lifts the sheet, menus and buttons off the page.
	Soft = func() Design {
		d, err := ParseDesign(softCSS, "soft.css")
		if err != nil {
			panic("the Soft design: " + err.Error())
		}
		d.Slug, d.Description, d.BuiltIn = "soft", "Rounded corners and gentle depth", true
		return d
	}()
	BuiltInDesigns = []Design{Plain, Soft}
)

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

// ParseDesign reads a design theme's stylesheet. Its name and author come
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
		return Design{}, errors.New("the design has no name: give it one with @name in a ==UserStyle== block")
	}
	if err := CheckDesign(css); err != nil {
		return Design{}, err
	}
	return d, nil
}

// colorVars are the variables a color theme sets, and the ones the UI's
// stylesheet derives from them: a design theme can use them, but not set them.
var colorVars = func() []string {
	names := []string{"ok-bg", "danger-bg"}
	for _, decl := range strings.Split(Light.Colors.declarations(), ";") {
		if name, _, ok := strings.Cut(strings.TrimSpace(decl), ":"); ok && strings.HasPrefix(name, "--") {
			names = append(names, strings.TrimPrefix(name, "--"))
		}
	}
	return names
}()

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	// A CSS escape: up to six hex digits and a space ending them, or any
	// other character.
	cssEscape = regexp.MustCompile(`\\(?:([0-9a-fA-F]{1,6})[ \t\n\f]?|(.))`)
	// What can load from an address: url() and src() must hold a data: URL,
	// and image() and image-set() (which take bare addresses) can't be used.
	loads     = regexp.MustCompile(`(?i)(?:^|[^\w-])(url|src)\(\s*['"]?\s*(data:)?`)
	takesAddr = regexp.MustCompile(`(?i)(?:^|[^\w-])(?:-webkit-)?(image|image-set|cross-fade)\(`)
	setsColor = regexp.MustCompile(`(?:^|[^\w-])--(` + strings.Join(colorVars, "|") + `)\s*:`)
	// A background declaration with an image in it; gradients are allowed.
	bgImage = regexp.MustCompile(`(?i)(?:^|[^\w-])background(?:-image)?\s*:[^;}]*(?:url|image-set|-webkit-image-set)\s*\(`)
)

// plainCSS is css as the browser reads it, for checking: without comments,
// which are taken out entirely (so u/**/rl( reads as url(, stricter than a
// browser), and with escapes (such as \75 rl for url) turned into what they
// stand for.
func plainCSS(css string) string {
	css = cssComment.ReplaceAllString(css, "")
	return cssEscape.ReplaceAllStringFunc(css, func(esc string) string {
		m := cssEscape.FindStringSubmatch(esc)
		if m[1] == "" {
			return m[2]
		}
		n, _ := strconv.ParseUint(m[1], 16, 32)
		if n == 0 || n > 0x10ffff {
			return "\uFFFD"
		}
		return string(rune(n))
	})
}

// CheckDesign rejects a design theme that would end its <style> element
// early, set the color theme's variables, put an image behind anything, or
// load anything from another site: a design is a file from someone else, and
// CSS that loads from an address can send what's on the page there.
func CheckDesign(css string) error {
	if err := CheckCSS(css); err != nil {
		return err
	}
	code := plainCSS(css)
	if m := setsColor.FindStringSubmatch(code); m != nil {
		return fmt.Errorf("a design can't set --%s: colors come from the color theme", m[1])
	}
	if bgImage.MatchString(code) {
		return errors.New("a design can't use background images")
	}
	if strings.Contains(strings.ToLower(code), "@import") {
		return errors.New("a design can't load other stylesheets with @import")
	}
	for _, m := range loads.FindAllStringSubmatch(code, -1) {
		if m[2] == "" {
			return fmt.Errorf("a design can't load anything from another site: %s() can only hold a data: URL", strings.ToLower(m[1]))
		}
	}
	if m := takesAddr.FindStringSubmatch(code); m != nil {
		return fmt.Errorf("a design can't use %s(): it can load from another site", strings.ToLower(m[1]))
	}
	return nil
}
