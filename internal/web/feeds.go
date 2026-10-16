package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/opml"
	"myfeed/internal/scheduler"
	"myfeed/internal/store"
)

// maxUpload caps request bodies, which matters for OPML uploads.
const maxUpload = 5 << 20

// ---- pages ----

type feedRow struct {
	ID       int64
	Name     string
	Schedule string // cron expression, empty for manual
	Timezone string
	Next     string // next run, in the feed's zone
	Sources  int
}

func feedRowOf(f store.Feed, now time.Time) feedRow {
	row := feedRow{ID: f.ID, Name: f.Name, Schedule: f.Schedule, Timezone: f.Timezone, Sources: f.SourceCount}
	if next := scheduler.Next(f.Schedule, f.Timezone, now); !next.IsZero() {
		row.Next = next.In(location(f.Timezone)).Format("Mon Jan 2, 15:04")
	}
	return row
}

func (s *Server) feeds(w http.ResponseWriter, r *http.Request) {
	feeds, err := s.Store.ListFeeds(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	now := time.Now()
	rows := make([]feedRow, len(feeds))
	for i, f := range feeds {
		rows[i] = feedRowOf(f, now)
	}
	s.render(w, r, "feeds", page{Title: "Feeds", Nav: "feeds", Data: rows})
}

type sourceRow struct {
	Name      string
	URL       string
	LastFetch string // empty if never fetched
	Error     string
}

func (s *Server) feed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	sources, err := s.Store.ListSources(r.Context(), f.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	loc := location(f.Timezone)
	rows := make([]sourceRow, len(sources))
	for i, src := range sources {
		rows[i] = sourceRow{Name: src.DisplayName(), URL: src.URL, Error: src.LastError}
		if !src.LastFetchedAt.IsZero() {
			rows[i].LastFetch = src.LastFetchedAt.In(loc).Format("Jan 2, 15:04")
		}
	}
	data := struct {
		Feed    feedRow
		Sources []sourceRow
	}{feedRowOf(f, time.Now()), rows}
	s.render(w, r, "feed", page{Title: f.Name, Nav: "feeds", Data: data})
}

// ---- feed actions ----

func (s *Server) createFeed(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		redirectErr(w, r, "/feeds", "Couldn't read the form: "+err.Error())
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	schedule := strings.TrimSpace(r.FormValue("schedule"))
	tz := strings.TrimSpace(r.FormValue("timezone"))
	if tz == "" {
		tz = "UTC"
	}
	if name == "" {
		redirectErr(w, r, "/feeds", "A feed needs a name.")
		return
	}
	if err := scheduler.Validate(schedule, tz); err != nil {
		redirectErr(w, r, "/feeds", err.Error())
		return
	}
	// Parse the OPML file before creating anything, so a bad file leaves no half-made feed.
	subs, err := uploadedOPML(r)
	if err != nil {
		redirectErr(w, r, "/feeds", err.Error())
		return
	}

	f, err := s.Store.CreateFeed(r.Context(), name, schedule, tz)
	if errors.Is(err, store.ErrExists) {
		redirectErr(w, r, "/feeds", fmt.Sprintf("There's already a feed called %q.", name))
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	notice := fmt.Sprintf("Created %s.", f.Name)
	if subs != nil {
		added, err := s.addSubscriptions(r.Context(), f.ID, subs)
		if err != nil {
			s.fail(w, err)
			return
		}
		notice = fmt.Sprintf("Created %s with %d sources.", f.Name, added)
	}
	redirect(w, r, feedPath(f), notice)
}

func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	schedule := strings.TrimSpace(r.FormValue("schedule"))
	tz := strings.TrimSpace(r.FormValue("timezone"))
	if err := scheduler.Validate(schedule, tz); err != nil {
		redirectErr(w, r, feedPath(f), err.Error())
		return
	}
	if err := s.Store.UpdateFeedSchedule(r.Context(), f.ID, schedule, tz); err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, feedPath(f), "Schedule saved. The scheduler picks it up within a minute.")
}

func (s *Server) deleteFeed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store.DeleteFeed(r.Context(), f.ID); err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/feeds", fmt.Sprintf("Deleted %s.", f.Name))
}

// ---- sources ----

func (s *Server) addSource(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	raw := strings.TrimSpace(r.FormValue("url"))
	if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		redirectErr(w, r, feedPath(f), fmt.Sprintf("%q isn't a web address. It should start with http:// or https://.", raw))
		return
	}
	added, err := s.Store.AddSource(r.Context(), f.ID, raw, "")
	if err != nil {
		s.fail(w, err)
		return
	}
	if !added {
		redirect(w, r, feedPath(f), "That source is already in this feed.")
		return
	}

	// Fetch it straight away so a wrong URL shows up now, not at publish time.
	sources, err := s.Store.ListSources(r.Context(), f.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var src store.Source
	for _, candidate := range sources {
		if candidate.URL == raw {
			src = candidate
		}
	}
	stats, err := s.Pipeline.Refresh(r.Context(), []store.Source{src})
	if err != nil {
		s.fail(w, err)
		return
	}
	if stats.Failed > 0 {
		redirectErr(w, r, feedPath(f), "Added, but fetching it failed. See the error next to it below.")
		return
	}
	redirect(w, r, feedPath(f), fmt.Sprintf("Source added (%d new items).", stats.NewItems))
}

func (s *Server) removeSource(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	err := s.Store.RemoveSource(r.Context(), f.ID, r.FormValue("url"))
	if errors.Is(err, store.ErrNotFound) {
		redirectErr(w, r, feedPath(f), "That source isn't in this feed.")
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, feedPath(f), "Source removed.")
}

func (s *Server) importOPML(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(maxUpload); err != nil {
		redirectErr(w, r, feedPath(f), "Couldn't read the upload: "+err.Error())
		return
	}
	subs, err := uploadedOPML(r)
	if err != nil {
		redirectErr(w, r, feedPath(f), err.Error())
		return
	}
	if subs == nil {
		redirectErr(w, r, feedPath(f), "Choose an OPML file to import.")
		return
	}
	added, err := s.addSubscriptions(r.Context(), f.ID, subs)
	if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, feedPath(f),
		fmt.Sprintf("Imported %d sources (%d already present).", added, len(subs)-added))
}

// uploadedOPML parses the "opml" file field. It returns nil when no file was chosen.
func uploadedOPML(r *http.Request) ([]opml.Subscription, error) {
	file, _, err := r.FormFile("opml")
	if errors.Is(err, http.ErrMissingFile) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer file.Close()
	subs, err := opml.Parse(file)
	if err != nil {
		return nil, fmt.Errorf("That file isn't valid OPML (%v).", err)
	}
	if subs == nil {
		subs = []opml.Subscription{}
	}
	return subs, nil
}

func (s *Server) addSubscriptions(ctx context.Context, feedID int64, subs []opml.Subscription) (int, error) {
	added := 0
	for _, sub := range subs {
		ok, err := s.Store.AddSource(ctx, feedID, sub.URL, sub.Title)
		if err != nil {
			return added, err
		}
		if ok {
			added++
		}
	}
	return added, nil
}

// ---- fetch / preview / publish ----

func (s *Server) fetchAll(w http.ResponseWriter, r *http.Request) {
	sources, err := s.Store.ListAllSources(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.refresh(w, r, "/feeds", sources)
}

func (s *Server) fetchFeed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	sources, err := s.Store.ListSources(r.Context(), f.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.refresh(w, r, feedPath(f), sources)
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request, back string, sources []store.Source) {
	stats, err := s.Pipeline.Refresh(r.Context(), sources)
	if err != nil {
		s.fail(w, err)
		return
	}
	notice := fmt.Sprintf("Fetched %d sources, %d new items.", stats.Sources, stats.NewItems)
	if stats.Failed > 0 {
		notice = fmt.Sprintf("Fetched %d sources (%d failed), %d new items.", stats.Sources, stats.Failed, stats.NewItems)
	}
	redirect(w, r, back, notice)
}

// captured is a Deliverer that keeps the message in memory, so previews
// are shown straight in the browser instead of being written to disk.
type captured struct{ msg deliver.Message }

func (c *captured) Deliver(_ context.Context, m deliver.Message) (string, error) {
	c.msg = m
	return "preview", nil
}

func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	var out captured
	p := *s.Pipeline
	p.Deliverer = &out
	res, err := p.Publish(r.Context(), f, true)
	if err != nil {
		s.fail(w, err)
		return
	}
	if res.Items == 0 {
		redirect(w, r, feedPath(f), "Nothing new to preview.")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, out.msg.HTML)
}

func (s *Server) publish(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	res, err := s.Pipeline.Publish(r.Context(), f, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	if res.Items == 0 {
		redirect(w, r, feedPath(f), "Nothing new to publish.")
		return
	}
	http.Redirect(w, r, "/editions/"+strconv.FormatInt(res.DeliveryID, 10), http.StatusSeeOther)
}

// ---- helpers ----

func feedPath(f store.Feed) string { return "/feeds/" + strconv.FormatInt(f.ID, 10) }

// feedFromPath loads the feed named by the {id} path segment, writing a 404
// and returning false if there isn't one.
func (s *Server) feedFromPath(w http.ResponseWriter, r *http.Request) (store.Feed, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Feed{}, false
	}
	f, err := s.Store.GetFeedByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return store.Feed{}, false
	} else if err != nil {
		s.fail(w, err)
		return store.Feed{}, false
	}
	return f, true
}
