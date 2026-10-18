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
	"myfeed/internal/schedule"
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
	Describe string // the schedule in words
	Timezone string
	Upcoming []string // next few runs, in the feed's zone
	Sources  int
}

// Next is the next scheduled run, or "" for a manual feed.
func (r feedRow) Next() string {
	if len(r.Upcoming) == 0 {
		return ""
	}
	return r.Upcoming[0]
}

func feedRowOf(f store.Feed, now time.Time) feedRow {
	row := feedRow{ID: f.ID, Name: f.Name, Schedule: f.Schedule, Describe: schedule.Describe(f.Schedule),
		Timezone: f.Timezone, Sources: f.SourceCount}
	loc := location(f.Timezone)
	for t := now; len(row.Upcoming) < 3; {
		if t = scheduler.Next(f.Schedule, f.Timezone, t); t.IsZero() {
			break
		}
		row.Upcoming = append(row.Upcoming, t.In(loc).Format("Mon Jan 2, 15:04"))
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
	ID        int64
	Name      string
	URL       string
	SiteURL   string
	LastFetch string // empty if never fetched
	Error     string
	Max       int // the source's own stories per edition, zero if it inherits
}

func sourceRowOf(src store.Source, loc *time.Location) sourceRow {
	row := sourceRow{ID: src.ID, Name: src.DisplayName(), URL: src.URL, SiteURL: src.SiteURL, Error: src.LastError,
		Max: src.MaxPerSource}
	if !src.LastFetchedAt.IsZero() {
		row.LastFetch = src.LastFetchedAt.In(loc).Format("Jan 2, 15:04")
	}
	return row
}

// sectionView is one section on the feed page, with its sources and the
// sections inside it.
type sectionView struct {
	ID          int64
	Name        string
	ParentID    int64
	ParentName  string // empty at the top of the feed
	Sources     []sourceRow
	Children    []sectionView
	First, Last bool            // among its siblings, for the move buttons
	Count       int             // sources in it and its subsections
	Subsections int             // sections inside it, at any depth
	Parents     []sectionOption // where it can be moved: anywhere but inside itself
}

// DeleteHint says what deleting the section does.
func (v sectionView) DeleteHint() string {
	hint := ""
	if v.Subsections > 0 {
		hint = fmt.Sprintf("Deletes the %d %s inside it too. ", v.Subsections, plural(v.Subsections, "section", "sections"))
	}
	where := "to the top of the feed"
	if v.ParentName != "" {
		where = "up to " + v.ParentName
	}
	return hint + "Its sources stay in the feed, moved " + where + "."
}

// DeleteConfirm is the question asked before deleting.
func (v sectionView) DeleteConfirm() string {
	return fmt.Sprintf("Delete the section %s? %s", v.Name, v.DeleteHint())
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
	sections, err := s.Store.ListSections(r.Context(), f.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	settings, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	loc := location(f.Timezone)
	outline := store.BuildOutline(sections, sources)
	options := sectionOptions(sections)

	var sectionViews func(parent *store.Outline) []sectionView
	sectionViews = func(parent *store.Outline) []sectionView {
		var out []sectionView
		for i, node := range parent.Children {
			v := sectionView{
				ID: node.Section.ID, Name: node.Section.Name, ParentID: node.Section.ParentID,
				ParentName: parent.Section.Name, First: i == 0, Last: i == len(parent.Children)-1,
				Count: node.SourceCount(), Children: sectionViews(node),
			}
			inside := map[int64]bool{node.Section.ID: true}
			node.Walk(func(n *store.Outline, _ int) {
				inside[n.Section.ID] = true
				v.Subsections++
			})
			for _, opt := range options {
				if !inside[opt.ID] {
					v.Parents = append(v.Parents, opt)
				}
			}
			for _, src := range node.Sources {
				v.Sources = append(v.Sources, sourceRowOf(src, loc))
			}
			out = append(out, v)
		}
		return out
	}

	data := struct {
		Feed      feedRow
		PerSource int // stories per source, for sources without their own
		Count     int
		Sources   []sourceRow // at the top of the feed
		Sections  []sectionView
		Options   []sectionOption
	}{Feed: feedRowOf(f, time.Now()), PerSource: settings.FeedPerSource(f), Count: len(sources), Sections: sectionViews(outline), Options: options}
	for _, src := range outline.Sources {
		data.Sources = append(data.Sources, sourceRowOf(src, loc))
	}
	s.render(w, r, "feed", page{Title: f.Name, Nav: "feeds", Data: data})
}

// ---- feed actions ----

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
	if !isWebURL(raw) {
		redirectErr(w, r, feedPath(f), fmt.Sprintf("%q isn't a web address. It should start with http:// or https://.", raw))
		return
	}
	sectionID, _ := strconv.ParseInt(r.FormValue("section"), 10, 64)
	added, err := s.Store.AddSource(r.Context(), f.ID, store.SourceFields{URL: raw, SectionID: sectionID})
	if errors.Is(err, store.ErrNotFound) {
		redirectErr(w, r, feedPath(f), "That section no longer exists.")
		return
	} else if err != nil {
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

// moveSource handles a drag on the feed page, which posts the source, the
// section it was dropped in and the source now after it (if any). It answers
// with a status only, since the page has already moved the row.
func (s *Server) moveSource(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	var ids [3]int64
	for i, name := range []string{"source", "section", "before"} {
		raw := r.FormValue(name)
		if raw == "" && name != "source" {
			continue
		}
		var err error
		if ids[i], err = strconv.ParseInt(raw, 10, 64); err != nil {
			http.Error(w, "bad "+name, http.StatusBadRequest)
			return
		}
	}
	err := s.Store.MoveSource(r.Context(), f.ID, ids[0], ids[1], ids[2])
	if errors.Is(err, store.ErrNotFound) {
		// Changed in another tab; the page reloads to show what's there now.
		http.Error(w, "The feed changed; reload the page.", http.StatusConflict)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// uploadedOPML parses the "opml" file field. It returns nil when no file was chosen.
func uploadedOPML(r *http.Request) (*opml.Document, error) {
	file, _, err := r.FormFile("opml")
	if errors.Is(err, http.ErrMissingFile) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer file.Close()
	root, err := opml.Parse(file)
	if err != nil {
		return nil, fmt.Errorf("That file isn't valid OPML (%v).", err)
	}
	return &root, nil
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

// capitalize upper-cases the first letter of an error message shown on its own.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// isWebURL reports whether s is an absolute http(s) URL.
func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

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
