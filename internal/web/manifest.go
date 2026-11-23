package web

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"

	"paperwait/internal/reader/site"
	"paperwait/internal/reader/theme"
)

// The web app manifest lets a phone install paperwait like an app, and puts it
// in the share menu: sharing a page opens /add with its link. Browsers
// fetch the manifest and icons without the session cookie, so they're
// served without a login; they hold nothing private.

//go:embed static
var static embed.FS

// manifest is the web app manifest. Its id stays "/" so the installed app
// is still the same one if its name changes.
func manifest(w http.ResponseWriter, r *http.Request) {
	paper := theme.Light.Colors.Paper
	type icon struct {
		Src     string `json:"src"`
		Sizes   string `json:"sizes"`
		Type    string `json:"type"`
		Purpose string `json:"purpose"`
	}
	var icons []icon
	for _, size := range []string{"192", "512"} {
		for _, purpose := range []string{"any", "maskable"} {
			icons = append(icons, icon{"/static/icon-" + size + ".png", size + "x" + size, "image/png", purpose})
		}
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	json.NewEncoder(w).Encode(map[string]any{
		"id":               "/",
		"name":             site.Name,
		"short_name":       site.Name,
		"start_url":        "/",
		"scope":            "/",
		"display":          "standalone",
		"background_color": paper,
		"theme_color":      paper,
		"icons":            icons,
		"share_target": map[string]any{
			"action": "/add",
			"method": "GET",
			"params": map[string]string{"title": "title", "text": "text", "url": "url"},
		},
	})
}

// public serves what browsers fetch without signing in, and passes the
// rest on to rest.
func public(rest http.Handler) http.Handler {
	files, _ := fs.Sub(static, "static")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest.webmanifest", manifest)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(files)))
	mux.Handle("/", rest)
	return mux
}
