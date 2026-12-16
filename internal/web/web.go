// Package web puts Paperwait's web UI together: the reader's pages and
// management's, in one site.
package web

import (
	"log/slog"
	"net/http"

	"paperwait/internal/builder"
	"paperwait/internal/manage/login"
	"paperwait/internal/manage/panel"
	"paperwait/internal/reader/archive"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// Handler serves the whole web UI. d sends editions when asked to, and codes
// confirming where to, and
// links emails password links, if it isn't nil.
func Handler(st *store.Store, b *builder.Builder, d *deliver.Deliverer, links *login.Links, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	frame := site.New(st, log)
	(&archive.Server{Site: frame, Builder: b, Deliver: d}).Register(mux)
	(&panel.Server{Site: frame, Builder: b, Deliver: d}).Register(mux)
	gate := &login.Server{Site: frame, Links: links}
	gate.Register(mux)
	// Reject form posts made from other sites, which a browser would
	// otherwise send along with the session cookie for this one.
	return http.NewCrossOriginProtection().Handler(public(gate.Gate(mux)))
}
