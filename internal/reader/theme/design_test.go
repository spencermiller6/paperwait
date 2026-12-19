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
	// It can set colors, and use fonts and pictures.
	if _, err := ParseDesign(`:root { --paper: red } body { background: url(data:image/png;base64,AAAA) }`, "ok.css"); err != nil {
		t.Errorf("colors and pictures: %v", err)
	}
}

func TestParseDesignRejects(t *testing.T) {
	for css, want := range map[string]string{
		"   ":                                    "the file is empty",
		"a { color: red } </STYLE><script>":      "the CSS can't contain </style>",
		"/*" + strings.Repeat("a", 1<<20) + "*/": "the CSS is over 1 MB",
	} {
		if _, err := ParseDesign(css, "x.css"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.40q: got %v, want %q", css, err, want)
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
	if Rounded.Name != "Rounded" || Rounded.Slug != "soft" || !strings.Contains(Rounded.CSS, "--radius:") {
		t.Errorf("rounded: %+v", Rounded)
	}
	if d, ok := FindDesign("soft", nil); !ok || !d.BuiltIn {
		t.Error("Rounded should be found by its slug")
	}
	if d, ok := FindDesign("newspaper", nil); !ok || !d.BuiltIn || d.Name != "Newspaper" {
		t.Errorf("Newspaper should be found by its slug: %+v", d)
	}
	if DesignSlugFor("Newspaper") != "newspaper-imported" {
		t.Error("an imported Newspaper should keep clear of the built-in one")
	}
	if _, ok := FindDesign("camo", []Design{{Slug: "camo"}}); !ok {
		t.Error("an imported design should be found")
	}
	if DesignSlugFor("Soft") != "soft-imported" || DesignSlugFor("My Camo!") != "my-camo" {
		t.Error("slugs")
	}
}

// An exported design reads back the same, and Plain's file is one to start
// a theme from.
func TestDesignFile(t *testing.T) {
	if d, err := ParseDesign(Rounded.File(), "x.css"); err != nil || d.Name != "Rounded" || d.CSS != Rounded.CSS {
		t.Errorf("rounded: %+v %v", d, err)
	}
	if d, err := ParseDesign(Plain.File(), "x.css"); err != nil || d.Name != "My theme" || !strings.Contains(d.CSS, "--radius: 0;") {
		t.Errorf("plain: %+v %v", d, err)
	}
}
