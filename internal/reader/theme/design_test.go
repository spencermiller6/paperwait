package theme

import (
	"strings"
	"testing"
)

func TestParseDesign(t *testing.T) {
	d, err := ParseDesign("/* ==UserStyle==\r\n@name  Camo \n@author Me <me@example.com>\n@version 1.0\n==/UserStyle== */\n"+
		":root { --radius: 12px; }\n.paper { border-color: var(--paper); background: linear-gradient(var(--tint), var(--paper)); }\n",
		"whatever.css")
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "Camo" || d.Author != "Me <me@example.com>" || !strings.HasPrefix(d.CSS, "/* ==UserStyle==\n") ||
		!strings.HasSuffix(d.CSS, "var(--paper)); }") {
		t.Errorf("parsed %+v", d)
	}
	// Without a name in the file, the file's own name is used.
	if d, err := ParseDesign(":root { --radius: 4px; }", "dir/Rounded Corners.css"); err != nil || d.Name != "Rounded Corners" || d.Author != "" {
		t.Errorf("unnamed: %+v %v", d, err)
	}
	// Fonts and pictures in the file itself are fine.
	if _, err := ParseDesign(`@font-face { font-family: Mine; src: url(data:font/woff2;base64,AAAA) format("woff2") }
		li::before { content: url( "DATA:image/svg+xml,%3Csvg%3E" ) }`, "ok.css"); err != nil {
		t.Errorf("data: URLs: %v", err)
	}
	// A color variable in a comment, or one whose name only starts like one, is fine.
	if _, err := ParseDesign("/* --paper: red; */ :root { --paper-edge: 2px; --my-ink: 1px }", "ok.css"); err != nil {
		t.Errorf("look-alikes: %v", err)
	}
}

func TestParseDesignRejects(t *testing.T) {
	for css, want := range map[string]string{
		"   ":                                                             "the file is empty",
		"a { color: red } </style><script>":                               "the CSS can't contain </style>",
		":root { --paper: #fff; }":                                        "a design can't set --paper: colors come from the color theme",
		":root{--on-primary:red}":                                         "a design can't set --on-primary",
		".x { --danger-bg : pink }":                                       "a design can't set --danger-bg",
		"body { background: #000 url(camo.webp) }":                        "a design can't use background images",
		"body { BACKGROUND-IMAGE: url('x.png') }":                         "a design can't use background images",
		"body { background-image: image-set(\"a.png\" 1x) }":              "a design can't use background images",
		"@import url(https://x.test/a.css);":                              "a design can't load other stylesheets with @import",
		"@IMPORT 'a.css';":                                                "a design can't load other stylesheets with @import",
		"@font-face { font-family: X; src: url(https://x.test/x.woff2) }": "a design can't load anything from another site: url() can only hold a data: URL",
		"a::after { content: url( 'https://x.test/a' ) }":                 "url() can only hold a data: URL",
		"a::after { content: src(\"https://x.test/a\") }":                 "src() can only hold a data: URL",
		"a { list-style-image: \\75 rl(https://x.test/a) }":               "url() can only hold a data: URL",
		"a { cursor: u/**/rl(https://x.test/a), auto }":                   "url() can only hold a data: URL",
		"@\\69 mport 'a.css';":                                            "@import",
		"a::after { content: image-set(\"https://x.test/a\" 1x) }":        "a design can't use image-set()",
		"a::after { content: -webkit-image-set(\"x\" 1x) }":               "a design can't use image-set()",
		":root { --p\\61 per: red }":                                      "a design can't set --paper",
	} {
		if _, err := ParseDesign(css, "x.css"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", css, err, want)
		}
	}
	if _, err := ParseDesign("a {}", ".css"); err == nil || !strings.Contains(err.Error(), "has no name") {
		t.Errorf("no name at all: %v", err)
	}
}

func TestBuiltInDesigns(t *testing.T) {
	if Plain.CSS != "" {
		t.Error("Plain should add nothing")
	}
	if Soft.Name != "Soft" || Soft.Slug != "soft" || !strings.Contains(Soft.CSS, "--radius:") {
		t.Errorf("soft: %+v", Soft)
	}
	if d, ok := FindDesign("soft", nil); !ok || !d.BuiltIn {
		t.Error("soft should be found")
	}
	if _, ok := FindDesign("camo", []Design{{Slug: "camo"}}); !ok {
		t.Error("an imported design should be found")
	}
	if DesignSlugFor("Soft") != "soft-imported" || DesignSlugFor("My Camo!") != "my-camo" {
		t.Error("slugs")
	}
}
