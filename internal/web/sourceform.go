package web

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"myfeed/internal/opml"
	"myfeed/internal/store"
	"myfeed/internal/textutil"
)

// The sources table on the feed form: one row per source, like the lines of
// an OPML file. Rows are submitted as parallel lists (src_key, src_title,
// src_url, src_site, src_section, src_max); src_key is the source ID, or "new-N" for a
// row added in the browser, and src_section is a section ID or empty for the
// top of the feed, and src_max is empty to use the feed's stories per source.
// A row is removed by checking src_remove=<key>.

// sourceEditRow is one row of the table.
type sourceEditRow struct {
	Key         string
	Title       string
	Placeholder string // the feed's own title, shown when Title is empty
	URL         string
	SiteURL     string
	SectionID   int64
	Sections    []sectionOption // every section, for the row's dropdown
	Max         string          // stories per edition, as entered; empty to inherit
	Default     int             // what an empty Max inherits, as its placeholder
	Remove      bool
	Failed      string // last fetch error, if any
	Problem     bool   // highlighted after a rejected save
}

// sectionOption is a section offered in a dropdown, labelled with its path.
type sectionOption struct {
	ID    int64
	Label string // "Tech / Go"
}

// sectionOptions lists a feed's sections in outline order.
func sectionOptions(sections []store.Section) []sectionOption {
	paths := store.SectionPaths(sections)
	var out []sectionOption
	store.BuildOutline(sections, nil).Walk(func(n *store.Outline, _ int) {
		out = append(out, sectionOption{ID: n.Section.ID, Label: strings.Join(paths[n.Section.ID], " / ")})
	})
	return out
}

// blankRow is the always-present empty row for adding a source without JavaScript.
func blankRow(n int) sourceEditRow { return sourceEditRow{Key: "new-" + strconv.Itoa(n)} }

// sourceRowsOf shows a feed's saved sources in outline order, plus one blank row.
func sourceRowsOf(outline *store.Outline) []sourceEditRow {
	var rows []sourceEditRow
	add := func(sources []store.Source) {
		for _, src := range sources {
			rows = append(rows, sourceEditRow{
				Key:         strconv.FormatInt(src.ID, 10),
				Title:       src.Title,
				Placeholder: src.FeedTitle,
				URL:         src.URL,
				SiteURL:     src.SiteURL,
				SectionID:   src.SectionID,
				Max:         limitText(src.MaxPerSource),
				Failed:      src.LastError,
			})
		}
	}
	add(outline.Sources)
	outline.Walk(func(n *store.Outline, _ int) { add(n.Sources) })
	return append(rows, blankRow(0))
}

// readSourceRows reads the submitted table. It returns the rows as typed (to
// show again if anything is wrong), the edits to apply, and any problems.
// saved and sections hold the feed's current sources and sections, so rows
// can only refer to those.
func readSourceRows(form url.Values, saved []store.Source, sections []store.Section) (rows []sourceEditRow, edits []store.SourceEdit, problems []string) {
	keys := form["src_key"]
	field := func(name string, i int) string {
		if vals := form[name]; i < len(vals) {
			return strings.TrimSpace(vals[i])
		}
		return ""
	}
	removed := form["src_remove"]
	byID := map[int64]store.Source{}
	for _, src := range saved {
		byID[src.ID] = src
	}
	sectionExists := map[int64]bool{0: true}
	for _, sec := range sections {
		sectionExists[sec.ID] = true
	}

	seen := map[string]int{} // URL -> row number, for spotting duplicates
	for i, key := range keys {
		row := sourceEditRow{
			Key:     key,
			Title:   field("src_title", i),
			URL:     field("src_url", i),
			SiteURL: field("src_site", i),
			Max:     field("src_max", i),
			Remove:  slices.Contains(removed, key),
		}
		badSection := false
		if raw := field("src_section", i); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			row.SectionID, badSection = n, err != nil || !sectionExists[n]
		}
		num := i + 1
		fail := func(msg string, args ...any) {
			row.Problem = true
			problems = append(problems, fmt.Sprintf("Row %d: ", num)+fmt.Sprintf(msg, args...))
		}

		var id int64
		if !strings.HasPrefix(key, "new-") {
			n, err := strconv.ParseInt(key, 10, 64)
			src, ok := byID[n]
			if err != nil || !ok {
				continue // gone since the page was loaded
			}
			id, row.Placeholder, row.Failed = n, src.FeedTitle, src.LastError
		}

		blank := row.Title == "" && row.URL == "" && row.SiteURL == ""
		switch {
		case row.Remove && id == 0, id == 0 && blank:
			rows = append(rows, row)
			continue // nothing to add
		case row.Remove:
			rows = append(rows, row)
			edits = append(edits, store.SourceEdit{ID: id, Remove: true})
			continue
		case row.URL == "":
			fail("a source needs a feed URL.")
		case !isWebURL(row.URL):
			fail("%q isn't a web address. It should start with http:// or https://.", row.URL)
		case seen[row.URL] != 0:
			fail("%s is already listed in row %d.", row.URL, seen[row.URL])
		default:
			seen[row.URL] = num
		}
		if row.SiteURL != "" && !isWebURL(row.SiteURL) {
			fail("the website %q should start with http:// or https://.", row.SiteURL)
		}
		if badSection {
			fail("its section no longer exists. Pick another one.")
			row.SectionID = 0
		}
		maxPerSource, err := parseLimit(row.Max, false)
		if err != nil {
			fail("%s.", err)
		}
		rows = append(rows, row) // after checks, so a problem is marked on the row
		edits = append(edits, store.SourceEdit{ID: id, SourceFields: store.SourceFields{
			URL: row.URL, Title: row.Title, SiteURL: row.SiteURL, SectionID: row.SectionID, MaxPerSource: maxPerSource,
		}})
	}

	// Keep a blank row at the end for the next source.
	if len(rows) == 0 || rows[len(rows)-1].URL != "" || rows[len(rows)-1].Remove {
		rows = append(rows, blankRow(len(keys)))
	}
	return rows, edits, problems
}

// limitText shows a stories-per-source limit in a field, empty for inherit.
func limitText(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// fetchNew fetches the given sources so a bad URL shows up straight away.
// It returns how many failed.
func (s *Server) fetchNew(r *http.Request, feedID int64, ids []int64) (failed int, err error) {
	if len(ids) == 0 {
		return 0, nil
	}
	all, err := s.Store.ListSources(r.Context(), feedID)
	if err != nil {
		return 0, err
	}
	var todo []store.Source
	for _, src := range all {
		if slices.Contains(ids, src.ID) {
			todo = append(todo, src)
		}
	}
	stats, err := s.Pipeline.Refresh(r.Context(), todo)
	return stats.Failed, err
}

// downloadOPML sends the feed's sources as an OPML file.
func (s *Server) downloadOPML(w http.ResponseWriter, r *http.Request) {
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
	var buf bytes.Buffer
	if err := opml.Write(&buf, opml.FromFeed(f, store.BuildOutline(sections, sources)), time.Now()); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.opml"`, textutil.Slug(f.Name)))
	w.Write(buf.Bytes())
}
