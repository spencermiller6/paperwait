package site

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"paperwait/internal/reader/theme"
)

func TestClientIP(t *testing.T) {
	for _, tc := range []struct{ remote, real, want string }{
		{"127.0.0.1:5000", "203.0.113.9", "203.0.113.9"}, // through the web server
		{"[::1]:5000", "2001:db8::1", "2001:db8::1"},
		{"127.0.0.1:5000", "", "127.0.0.1"},
		{"127.0.0.1:5000", "not an address", "127.0.0.1"},
		{"198.51.100.7:5000", "203.0.113.9", "198.51.100.7"}, // straight in: the header can't be trusted
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		if tc.real != "" {
			r.Header.Set("X-Real-IP", tc.real)
		}
		if got := ClientIP(r); got != tc.want {
			t.Errorf("%s with X-Real-IP %q: got %s, want %s", tc.remote, tc.real, got, tc.want)
		}
	}
}

// The file Plain is exported as sets the variables to the stylesheet's own
// defaults, so starting a theme from it changes nothing by itself.
func TestStarterMatchesDefaults(t *testing.T) {
	layout, err := templates.ReadFile("templates/layout.html.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	decls := regexp.MustCompile(`(?m)^  (--[a-z0-9-]+: .*;)$`).FindAllStringSubmatch(theme.Plain.File(), -1)
	if len(decls) != 9 {
		t.Errorf("the file sets %d variables, want 9", len(decls))
	}
	for _, d := range decls {
		if !strings.Contains(string(layout), d[1]) {
			t.Errorf("%s isn't the stylesheet's default", d[1])
		}
	}
}

// The fonts the built-in CSS themes load are served.
func TestDesignFontsServed(t *testing.T) {
	fonts := 0
	for _, d := range theme.BuiltInDesigns {
		for _, m := range regexp.MustCompile(`url\((/static/[^)]+)\)`).FindAllStringSubmatch(d.CSS, -1) {
			fonts++
			w := httptest.NewRecorder()
			Static().ServeHTTP(w, httptest.NewRequest("GET", m[1], nil))
			if w.Code != 200 {
				t.Errorf("%s: %s gives %d", d.Name, m[1], w.Code)
			}
		}
	}
	if fonts == 0 {
		t.Error("no built-in CSS theme loads a font")
	}
}
