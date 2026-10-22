package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/digest"
	"myfeed/internal/opml"
	"myfeed/internal/schedule"
	"myfeed/internal/store"
)

// maxUpload caps request bodies, which matters for OPML uploads.
const maxUpload = 5 << 20

// ---- pages ----

type feedRow struct {
	ID       int64
	Name     string
	Schedule string // cron expression
	Describe string // the schedule in words
	Timezone string
	Upcoming []string // next few runs, in the feed's zone
	Sources  int
}

// Next is the next scheduled run, or "" if it has none.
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
		if t = schedule.Next(f.Schedule, f.Timezone, t); t.IsZero() {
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
	Values    []string // its fields' values, in order, leaving out empty ones
	URL       string
	SiteURL   string
	LastFetch string // empty if never fetched
	Error     string
	Max       int // the source's own stories per edition, zero if it inherits
}

func sourceRowOf(src store.Source, fields []store.Field, loc *time.Location) sourceRow {
	row := sourceRow{ID: src.ID, Name: src.DisplayName(), URL: src.URL, SiteURL: src.SiteURL, Error: src.LastError,
		Max: src.MaxPerSource}
	if !src.LastFetchedAt.IsZero() {
		row.LastFetch = src.LastFetchedAt.In(loc).Format("Jan 2, 15:04")
	}
	for _, f := range fields {
		if v := src.Value(f); v != "" {
			row.Values = append(row.Values, v)
		}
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
	Sorted      bool            // the feed keeps sections A–Z, so there are no move buttons
	Count       int             // sources in it and its subsections
	Subsections int             // sections inside it, at any depth
	Parents     []sectionOption // where it can be moved: anywhere but inside itself
}

// groupView is one heading on the page of a feed that groups its sources by
// a field: a value of the field, or Other for sources with none.
type groupView struct {
	Name    string
	Other   bool
	Sources []sourceRow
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
	fields, err := s.Store.ListFields(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	loc := location(f.Timezone)
	outline := store.Arrange(f, sections, sources, fields)
	options := sectionOptions(sections)

	var sectionViews func(parent *store.Outline) []sectionView
	sectionViews = func(parent *store.Outline) []sectionView {
		var out []sectionView
		for i, node := range parent.Children {
			v := sectionView{
				ID: node.Section.ID, Name: node.Section.Name, ParentID: node.Section.ParentID,
				ParentName: parent.Section.Name, First: i == 0, Last: i == len(parent.Children)-1,
				Sorted: f.SortSections != store.SortManual,
				Count:  node.SourceCount(), Children: sectionViews(node),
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
				v.Sources = append(v.Sources, sourceRowOf(src, fields, loc))
			}
			out = append(out, v)
		}
		return out
	}

	data := struct {
		Feed      feedRow
		PerSource int // stories per source, for sources without their own
		Count     int
		Sorted    bool        // the feed keeps sources A–Z, so they can't be dragged
		Sources   []sourceRow // at the top of the feed
		Sections  []sectionView
		Options   []sectionOption
		GroupedBy string       // the field the feed groups by, instead of its sections; empty if none
		Groups    []groupView  // its groups, when it has them
		Since     string       // when the period an edition made now would cover starts
		BlockEnd  string       // when the block it\'s in ends, for a scheduled feed
		Others    []feedOption // feeds sources can be copied or moved to
	}{Feed: feedRowOf(f, time.Now()), PerSource: settings.FeedPerSource(f), Count: len(sources),
		Sorted: f.SortSources != store.SortManual, Options: options}
	if data.Others, err = s.otherFeeds(r, f); err != nil {
		s.fail(w, err)
		return
	}
	period, blockEnd := digest.Current(f, time.Now())
	data.Since = period.Start.In(loc).Format("Mon Jan 2, 15:04")
	data.BlockEnd = blockEnd.In(loc).Format("Mon Jan 2, 15:04")
	if id, ok := f.Layout.FieldID(); ok {
		for _, fl := range fields {
			if fl.ID == id {
				data.GroupedBy = fl.Name
			}
		}
	}
	if data.GroupedBy != "" {
		// The heading already shows the grouped field's value.
		id, _ := f.Layout.FieldID()
		shown := slices.DeleteFunc(slices.Clone(fields), func(fl store.Field) bool { return fl.ID == id })
		for _, node := range outline.Children {
			g := groupView{Name: node.Section.Name, Other: node.Section.ID == 0 && node.Section.Name == store.OtherGroup}
			for _, src := range node.Sources {
				g.Sources = append(g.Sources, sourceRowOf(src, shown, loc))
			}
			data.Groups = append(data.Groups, g)
		}
	} else {
		data.Sections = sectionViews(outline)
		for _, src := range outline.Sources {
			data.Sources = append(data.Sources, sourceRowOf(src, fields, loc))
		}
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
		redirect(w, r, feedPath(f), noStoriesYet(f))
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
		redirect(w, r, feedPath(f), noStoriesYet(f))
		return
	}
	http.Redirect(w, r, "/editions/"+strconv.FormatInt(res.EditionID, 10), http.StatusSeeOther)
}

// ---- helpers ----

// noStoriesYet says there's nothing to preview yet in f's next edition.
func noStoriesYet(f store.Feed) string {
	_, end := digest.Current(f, time.Now())
	return fmt.Sprintf("No stories yet for the %s edition.", end.In(location(f.Timezone)).Format("Mon Jan 2, 15:04"))
}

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
