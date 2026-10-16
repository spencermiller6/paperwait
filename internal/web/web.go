// Package web serves a browser UI for reading past editions.
package web

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"myfeed/internal/store"
)

//go:embed templates/*
var templates embed.FS

var indexTmpl = template.Must(template.ParseFS(templates, "templates/index.html.tmpl"))

// editionLimit caps the archive page; older editions stay on disk.
const editionLimit = 200

type Server struct {
	Store *store.Store
	Log   *slog.Logger
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /editions/{id}", s.edition)
	return mux
}

// ListenAndServe serves until ctx is cancelled, then shuts down gracefully.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	s.Log.Info("web ui listening", "url", "http://"+ln.Addr().String())

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// editionView is one row on the archive page.
type editionView struct {
	ID    int64
	Feed  string
	Date  string // "Friday, 16 October 2026"
	Time  string // "06:00"
	Items int
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	ds, err := s.Store.ListDeliveries(r.Context(), editionLimit)
	if err != nil {
		s.fail(w, err)
		return
	}
	views := make([]editionView, len(ds))
	for i, d := range ds {
		loc, err := time.LoadLocation(d.Timezone)
		if err != nil {
			loc = time.UTC
		}
		sent := d.SentAt.In(loc)
		views[i] = editionView{
			ID:    d.ID,
			Feed:  d.FeedName,
			Date:  sent.Format("Monday, 2 January 2006"),
			Time:  sent.Format("15:04"),
			Items: d.ItemCount,
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := indexTmpl.Execute(w, struct{ Editions []editionView }{views}); err != nil {
		s.Log.Error("render index", "err", err)
	}
}

// edition serves the HTML file recorded for a delivery. Only paths stored by
// RecordDelivery are ever read, never anything taken from the request.
func (s *Server) edition(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.Store.GetDelivery(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	body, err := os.ReadFile(d.Destination)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "This edition's file is no longer on disk.", http.StatusGone)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(body)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.Log.Error("web request failed", "err", err)
	http.Error(w, "Something went wrong.", http.StatusInternalServerError)
}
