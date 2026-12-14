package panel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/builder/schedule"
	"paperwait/internal/manage/opml"
	"paperwait/internal/reader"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// maxUpload caps request bodies, which matters for OPML uploads.
const maxUpload = 5 << 20

// ---- pages ----

type feedRow struct {
	ID       int64
	Name     string
	Schedule string   // cron expression
	Describe string   // the schedule in words
	Timezone string   // the account's, which the schedule runs in
	Upcoming []string // next few runs
	Sources  int
	Failing  int    // sources whose last fetch failed
	Pin      string // undoing its pin, like "Unpin from sidebar"; empty if it isn't pinned
}

// Next is the next scheduled run, or "" if it has none.
func (r feedRow) Next() string {
	if len(r.Upcoming) == 0 {
		return ""
	}
	return r.Upcoming[0]
}

func feedRowOf(set store.Settings, f store.Feed, now time.Time) feedRow {
	dates := reader.DatesOf(set)
	row := feedRow{ID: f.ID, Name: f.Name, Schedule: f.Schedule, Describe: schedule.Describe(f.Schedule, dates.Clock),
		Timezone: set.Timezone, Sources: f.SourceCount}
	for t := now; len(row.Upcoming) < 3; {
		if t = schedule.Next(f.Schedule, set.Timezone, t); t.IsZero() {
			break
		}
		row.Upcoming = append(row.Upcoming, dates.DayTime(t))
	}
	return row
}

// feedsPage is what the "feeds" template needs: every feed, and how many
// sources are failing across them.
type feedsPage struct {
	Feeds   []feedRow
	Failing int
}

func (s *Server) feeds(w http.ResponseWriter, r *http.Request) {
	groups, feeds, err := s.failingByFeed(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	set, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	failing := map[int64]int{}
	var page feedsPage
	for _, g := range groups {
		failing[g.ID] = len(g.Sources)
		page.Failing += len(g.Sources)
	}
	pins, err := s.Store(r).PinnedFeeds(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	pinned := map[int64]bool{}
	for _, f := range pins {
		pinned[f.ID] = true
	}
	now := time.Now()
	for _, f := range feeds {
		row := feedRowOf(set, f, now)
		row.Failing = failing[f.ID]
		if pinned[f.ID] {
			row.Pin = "Unpin from " + site.LinkPlaceName(set.Links)
		}
		page.Feeds = append(page.Feeds, row)
	}
	s.render(w, r, "feeds", site.Page{Title: "Feeds", Nav: "feeds", Data: page})
}

// failingGroup is a feed and its sources whose last fetch failed.
type failingGroup struct {
	ID      int64
	Name    string
	Path    string
	Sources []sourceRow
}

// failingByFeed returns the failing sources grouped by feed, in feed order,
// leaving out feeds with none, and every feed.
func (s *Server) failingByFeed(r *http.Request) ([]failingGroup, []store.Feed, error) {
	feeds, err := s.Store(r).ListFeeds(r.Context())
	if err != nil {
		return nil, nil, err
	}
	sources, err := s.Store(r).ListAllSources(r.Context())
	if err != nil {
		return nil, nil, err
	}
	dates, err := s.Dates(r)
	if err != nil {
		return nil, nil, err
	}
	byFeed := map[int64][]sourceRow{}
	for _, src := range sources {
		if src.LastError != "" {
			byFeed[src.FeedID] = append(byFeed[src.FeedID], sourceRowOf(dates, src))
		}
	}
	var groups []failingGroup
	for _, f := range feeds {
		if rows := byFeed[f.ID]; len(rows) > 0 {
			groups = append(groups, failingGroup{ID: f.ID, Name: f.Name, Path: site.FeedPath(f), Sources: rows})
		}
	}
	return groups, feeds, nil
}

// failing is the page of failing sources, grouped by feed, to fix or delete.
func (s *Server) failing(w http.ResponseWriter, r *http.Request) {
	groups, _, err := s.failingByFeed(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.render(w, r, "failing", site.Page{Title: "Failing sources", Nav: "feeds", Data: groups})
}

type sourceRow struct {
	ID        int64
	Name      string
	Author    string // as its feed reports it
	URL       string
	SiteURL   string
	LastFetch string // empty if never fetched
	Error     string
	Max       int // the source's own stories per edition, zero if it inherits
}

func sourceRowOf(dates reader.Dates, src store.Source) sourceRow {
	row := sourceRow{ID: src.ID, Name: src.DisplayName(), Author: src.FeedAuthor, URL: src.URL, SiteURL: src.SiteURL,
		Error: src.LastError, Max: src.MaxPerSource}
	if !src.LastFetchedAt.IsZero() {
		row.LastFetch = dates.DateTime(src.LastFetchedAt)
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
	MovesTo     string // where its sources go if it's deleted; empty if nowhere
	Sources     []sourceRow
	Children    []sectionView
	First, Last bool            // among its siblings, for the move buttons
	Sorted      bool            // the feed keeps sections A–Z, so there are no move buttons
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
	switch {
	case v.ParentName != "":
		return hint + "Its sources stay in the feed, moved up to " + v.ParentName + "."
	case v.MovesTo != "":
		return hint + "Its sources stay in the feed, moved to " + v.MovesTo + "."
	}
	return hint + "It's the feed's only section, so it can only be deleted while it has no sources."
}

// DeleteConfirm is the question asked before deleting.
func (v sectionView) DeleteConfirm() string {
	return fmt.Sprintf("Delete the section %s? %s", v.Name, v.DeleteHint())
}

func (s *Server) feed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	sources, err := s.Store(r).ListSources(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	sections, err := s.Store(r).ListSections(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	settings, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	dates := reader.DatesOf(settings)
	outline := store.Arrange(f, sections, sources)
	options := sectionOptions(sections)

	// A top-level section's sources go to the first other one, in the order
	// they were arranged in.
	var topLevel []store.Section
	for _, sec := range sections {
		if sec.ParentID == 0 {
			topLevel = append(topLevel, sec)
		}
	}
	movesTo := func(id int64) string {
		for _, sec := range topLevel {
			if sec.ID != id {
				return sec.Name
			}
		}
		return ""
	}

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
			if v.ParentID == 0 {
				v.MovesTo = movesTo(v.ID)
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
				v.Sources = append(v.Sources, sourceRowOf(dates, src))
			}
			out = append(out, v)
		}
		return out
	}

	data := struct {
		Feed     feedRow
		Count    int
		Sorted   bool // the feed keeps sources A–Z, so they can't be dragged
		Sections []sectionView
		Options  []sectionOption
		Others   []feedOption // feeds sources can be copied or moved to
	}{Feed: feedRowOf(settings, f, time.Now()), Count: len(sources),
		Sorted: f.SortSources != store.SortManual, Options: options}
	if data.Others, err = s.otherFeeds(r, f); err != nil {
		s.Fail(w, err)
		return
	}
	data.Sections = sectionViews(outline)
	s.render(w, r, "feed", site.Page{Title: f.Name, Nav: "feeds", Data: data, Parent: feedsParent})
}

// ---- feed actions ----

func (s *Server) deleteFeed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	leftovers, err := s.Builder.DeleteFeed(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/feeds", deletedFeeds(f.Name, leftovers))
}

// pinFeed pins the feed to the site's links, or with on=0 unpins it.
func (s *Server) pinFeed(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	set, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	on := r.FormValue("on") != "0"
	if err := s.Store(r).SetFeedPinned(r.Context(), f.ID, on); err != nil {
		s.Fail(w, err)
		return
	}
	place := site.LinkPlaceName(set.Links)
	if on {
		site.Redirect(w, r, "/feeds", fmt.Sprintf("Pinned %s to the %s.", f.Name, place))
		return
	}
	site.Redirect(w, r, "/feeds", fmt.Sprintf("Unpinned %s from the %s.", f.Name, place))
}

// deletedFeeds says that the feeds named were deleted, and where to delete
// the addresses of their email sources left over.
func deletedFeeds(names string, leftovers []string) string {
	switch len(leftovers) {
	case 0:
		return fmt.Sprintf("Deleted %s.", names)
	case 1:
		return fmt.Sprintf("Deleted %s, but the address of an email source in it may still take mail: delete it at %s.",
			names, leftovers[0])
	default:
		return fmt.Sprintf("Deleted %s, but the addresses of %d email sources in it may still take mail: delete them at %s.",
			names, len(leftovers), strings.Join(leftovers, ", "))
	}
}

// moveFeed handles a drag on the Feeds page, which posts the feed and the
// feed it's now before, if any.
func (s *Server) moveFeed(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.FormValue("item"), 10, 64)
	if err != nil {
		http.Error(w, "bad item", http.StatusBadRequest)
		return
	}
	var before int64
	if raw := r.FormValue("before"); raw != "" {
		if before, err = strconv.ParseInt(raw, 10, 64); err != nil {
			http.Error(w, "bad before", http.StatusBadRequest)
			return
		}
	}
	err = s.Store(r).MoveFeed(r.Context(), id, before)
	if errors.Is(err, store.ErrNotFound) {
		// Changed in another tab; the page reloads to show what's there now.
		http.Error(w, "Feeds changed; reload the page.", http.StatusConflict)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteTicked deletes the feeds ticked on the Feeds page.
func (s *Server) deleteTicked(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var names, leftovers []string
	for _, raw := range r.Form["feed"] {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			http.Error(w, "bad feed", http.StatusBadRequest)
			return
		}
		f, err := s.Store(r).GetFeedByID(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			s.Fail(w, err)
			return
		}
		left, err := s.Builder.DeleteFeed(r.Context(), f.ID)
		if err != nil {
			s.Fail(w, err)
			return
		}
		names, leftovers = append(names, f.Name), append(leftovers, left...)
	}
	if len(names) == 0 {
		site.RedirectErr(w, r, "/feeds", "Select the feeds to delete first.")
		return
	}
	site.Redirect(w, r, "/feeds", deletedFeeds(strings.Join(names, ", "), leftovers))
}

// ---- sources ----

// moveSource handles a drag on the feed page, which posts the source, the
// section it was dropped in and the source now after it (if any). It answers
// with a status only, since the page has already moved the row.
func (s *Server) moveSource(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	var ids [3]int64
	for i, name := range []string{"item", "group", "before"} {
		raw := r.FormValue(name)
		if raw == "" && name != "item" {
			continue
		}
		var err error
		if ids[i], err = strconv.ParseInt(raw, 10, 64); err != nil {
			http.Error(w, "bad "+name, http.StatusBadRequest)
			return
		}
	}
	err := s.Store(r).MoveSource(r.Context(), f.ID, ids[0], ids[1], ids[2])
	if errors.Is(err, store.ErrNotFound) {
		// Changed in another tab; the page reloads to show what's there now.
		http.Error(w, "The feed changed; reload the page.", http.StatusConflict)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	// From a source's menu, rather than dragging: back to the source.
	if r.FormValue("back") == "feed" {
		http.Redirect(w, r, site.FeedPath(f)+"#source-"+strconv.FormatInt(ids[0], 10), http.StatusSeeOther)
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

// ---- helpers ----

// fetchAdded fetches the sources an import added, those not among before.
// The import has worked by then, so a problem is only logged.
func (s *Server) fetchAdded(r *http.Request, before []store.Source) {
	if _, err := s.Builder.FetchAdded(r.Context(), s.Store(r), before); err != nil {
		s.Log.Error("fetch imported sources", "err", err)
	}
}

// capitalize upper-cases the first letter of an error message shown on its own.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
