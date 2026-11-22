// Package web puts myfeed's web UI together: the reader's pages and
// management's, in one site.
package web

import (
	"log/slog"
	"net/http"

	"myfeed/internal/builder"
	"myfeed/internal/manage/login"
	"myfeed/internal/manage/panel"
	"myfeed/internal/reader/archive"
	"myfeed/internal/reader/site"
	"myfeed/internal/store"
)

// Handler serves the whole web UI.
func Handler(st *store.Store, b *builder.Builder, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	frame := site.Site{Store: st, Log: log}
	(&archive.Server{Site: frame, Builder: b}).Register(mux)
	(&panel.Server{Site: frame, Builder: b}).Register(mux)
	gate := &login.Server{Site: frame}
	gate.Register(mux)
	// Reject form posts made from other sites, which a browser would
	// otherwise send along with the session cookie for this one.
	return http.NewCrossOriginProtection().Handler(public(gate.Gate(mux)))
}
