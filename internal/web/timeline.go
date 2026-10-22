package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"myfeed/internal/digest"
	"myfeed/internal/schedule"
	"myfeed/internal/scheduler"
	"myfeed/internal/store"
)

// A feed's page in the archive is a timeline of the blocks of its schedule,
// newest first: the editions it has, and the blocks it doesn't have one
// for, which are built when opened. A deleted feed has no schedule, so its
// page has only the editions it left.

// timelinePage is how many rows a page of a feed's timeline has.
const timelinePage = 30

// timelineFeed returns the feed whose editions are series, if it still
// exists with a schedule to have blocks.
func (s *Server) timelineFeed(r *http.Request, series int64) (store.Feed, bool, error) {
	if series <= 0 {
		return store.Feed{}, false, nil
	}
	f, err := s.Store.GetFeedByID(r.Context(), series)
	if errors.Is(err, store.ErrNotFound) {
		return f, false, nil
	}
	return f, err == nil && scheduler.Validate(f.Schedule, f.Timezone) == nil, err
}

// seriesPage shows one feed's editions: as a timeline of its blocks while
// the feed exists, otherwise the editions it left. ?before= pages back
// through the timeline, to rows before that Unix time.
func (s *Server) seriesPage(w http.ResponseWriter, r *http.Request, series int64) {
	f, ok, err := s.timelineFeed(r, series)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := archivePage{Series: series}
	if !ok {
		es, err := s.Store.ListEditions(r.Context(), editionLimit, series)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, e := range es {
			data.Editions = append(data.Editions, editionViewOf(e))
		}
		if len(es) > 0 {
			data.Feed = es[0].FeedName
		}
	} else {
		before := time.Unix(1<<62, 0) // the first page has everything
		if raw := r.URL.Query().Get("before"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			before, data.Newest = time.Unix(n, 0), true
		}
		rows, more, err := s.timeline(r, f, before)
		if err != nil {
			s.fail(w, err)
			return
		}
		data.Feed, data.Editions, data.Timeline = f.Name, rows, true
		data.Schedule = schedule.Describe(f.Schedule)
		if more {
			data.Older = fmt.Sprintf("/?series=%d&before=%d", series, rows[len(rows)-1].at.Unix())
		}
	}
	title := "Editions"
	if data.Feed != "" {
		title = data.Feed + " editions"
	}
	s.render(w, r, "editions", page{Title: title, Nav: "editions", Data: data})
}

// timeline returns up to a page of f's timeline from before back, newest
// first, and whether there's more before it. A block's row is left out when
// it has a complete edition, which has its own row. Blocks go back to the
// first one that ended after the feed was made.
func (s *Server) timeline(r *http.Request, f store.Feed, before time.Time) (rows []editionView, more bool, err error) {
	// Blocks that have ended, before before.
	top := before
	if now := time.Now(); top.After(now) {
		top = now.Add(time.Second)
	}
	var ends []time.Time
	for end := schedule.Prev(f.Schedule, f.Timezone, top); !end.IsZero() && end.After(f.CreatedAt) &&
		len(ends) <= timelinePage; end = schedule.Prev(f.Schedule, f.Timezone, end) {
		ends = append(ends, end)
	}
	// Editions older than every block shown can't make the page.
	from := time.Unix(0, 0)
	if len(ends) > timelinePage {
		from = ends[len(ends)-1]
	}
	es, err := s.Store.EditionsBetween(r.Context(), f.ID, from, before.Add(-time.Second))
	if err != nil {
		return nil, false, err
	}
	complete := map[int64]bool{}
	for _, e := range es {
		rows = append(rows, editionViewOf(e))
		if !e.BlockEnd.IsZero() && !e.Partial() {
			complete[e.BlockEnd.Unix()] = true
		}
	}
	if len(ends) > 0 {
		// How many stories each block has, before filters.
		times, err := s.Store.StoryTimes(r.Context(), f.ID, store.Period{
			Start: schedule.Prev(f.Schedule, f.Timezone, ends[len(ends)-1]), End: ends[0]})
		if err != nil {
			return nil, false, err
		}
		stories := map[int64]int{}
		for _, t := range times {
			stories[digest.BlockOf(f, t).Unix()]++
		}
		loc := location(f.Timezone)
		for _, end := range ends {
			if complete[end.Unix()] {
				continue
			}
			at := end.In(loc)
			row := editionView{Feed: f.Name, Date: at.Format("Monday, 2 January 2006"), Time: at.Format("15:04"),
				Items: stories[end.Unix()], at: end}
			if row.Items > 0 {
				row.Block = blockPath(f, end)
			}
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b editionView) int { return b.at.Compare(a.at) })
	if len(rows) > timelinePage {
		return rows[:timelinePage], true, nil
	}
	return rows, false, nil
}

func blockPath(f store.Feed, end time.Time) string {
	return fmt.Sprintf("%s/blocks/%d", feedPath(f), end.Unix())
}

// block opens the edition of one of a feed's past blocks, building it from
// the stories stored if it hasn't got one.
func (s *Server) block(w http.ResponseWriter, r *http.Request) {
	f, ok := s.feedFromPath(w, r)
	if !ok {
		return
	}
	n, err := strconv.ParseInt(r.PathValue("end"), 10, 64)
	end := time.Unix(n, 0)
	if err != nil || !digest.IsRun(f, end) || end.After(time.Now()) {
		http.NotFound(w, r)
		return
	}
	if e, ok, err := s.Store.BlockEdition(r.Context(), f.ID, end); err != nil {
		s.fail(w, err)
		return
	} else if ok && !e.Partial() {
		http.Redirect(w, r, "/editions/"+strconv.FormatInt(e.ID, 10), http.StatusSeeOther)
		return
	}
	res, err := s.Pipeline.BuildBlock(r.Context(), f, end)
	if err != nil {
		s.fail(w, err)
		return
	}
	if res.Items == 0 {
		redirect(w, r, fmt.Sprintf("/?series=%d", f.ID), fmt.Sprintf("The block ending %s has no stories to show.",
			end.In(location(f.Timezone)).Format("Mon Jan 2, 15:04")))
		return
	}
	http.Redirect(w, r, "/editions/"+strconv.FormatInt(res.EditionID, 10), http.StatusSeeOther)
}

// A timelineStep is the row before or after an edition on its feed's
// timeline: another edition, or a block with stories but no edition yet.
type timelineStep struct {
	URL   string
	Label string // "Tue Oct 20, 06:00"
	New   bool   // a block that hasn't got an edition, built when opened
}

// steps returns the rows either side of e on its feed's timeline, nil at
// either end. Blocks without stories are skipped, as there's nothing to
// read in them.
func (s *Server) steps(r *http.Request, e store.Edition) (older, newer *timelineStep, err error) {
	ctx := r.Context()
	o, n, hasOlder, hasNewer, err := s.Store.AdjacentEditions(ctx, e)
	if err != nil {
		return nil, nil, err
	}
	if hasOlder {
		older = &timelineStep{URL: "/editions/" + strconv.FormatInt(o.ID, 10), Label: editionTime(o)}
	}
	if hasNewer {
		newer = &timelineStep{URL: "/editions/" + strconv.FormatInt(n.ID, 10), Label: editionTime(n)}
	}
	f, ok, err := s.timelineFeed(r, e.Series)
	if err != nil || !ok {
		return older, newer, err
	}
	label := func(end time.Time) string { return end.In(location(f.Timezone)).Format("Mon Jan 2, 15:04") }
	// The block of the latest story in the blocks that ended before this
	// edition's, if it ended after the feed was made and is later than the
	// older edition.
	at := schedule.Prev(f.Schedule, f.Timezone, e.Period.End)
	if !e.BlockEnd.IsZero() {
		at = schedule.Prev(f.Schedule, f.Timezone, e.BlockEnd)
	}
	if t, ok, err := s.Store.LatestStoryBefore(ctx, f.ID, at); err != nil {
		return nil, nil, err
	} else if ok {
		if end := digest.BlockOf(f, t); end.After(f.CreatedAt) && (!hasOlder || end.After(o.Period.End)) {
			older = &timelineStep{URL: blockPath(f, end), Label: label(end), New: true}
		}
	}
	// Likewise the block of the earliest story after this edition's block,
	// if it has ended and is earlier than the newer edition.
	after := e.Period.End
	if !e.BlockEnd.IsZero() {
		after = e.BlockEnd
	}
	if t, ok, err := s.Store.EarliestStoryAfter(ctx, f.ID, after); err != nil {
		return nil, nil, err
	} else if ok {
		if end := digest.BlockOf(f, t); !end.After(digest.LastRun(f, time.Now())) && (!hasNewer || end.Before(n.Period.End)) {
			newer = &timelineStep{URL: blockPath(f, end), Label: label(end), New: true}
		}
	}
	return older, newer, nil
}
