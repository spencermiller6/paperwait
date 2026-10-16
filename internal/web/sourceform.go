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
// src_url, src_site, src_folder); src_key is the source ID, or "new-N" for a
// row added in the browser. A row is removed by checking src_remove=<key>.

// sourceEditRow is one row of the table.
type sourceEditRow struct {
	Key         string
	Title       string
	Placeholder string // the feed's own title, shown when Title is empty
	URL         string
	SiteURL     string
	Folder      string
	Remove      bool
	Failed      string // last fetch error, if any
	Problem     bool   // highlighted after a rejected save
}

// blankRow is the always-present empty row for adding a source without JavaScript.
func blankRow(n int) sourceEditRow { return sourceEditRow{Key: "new-" + strconv.Itoa(n)} }

// sourceRowsOf shows a feed's saved sources, plus one blank row.
func sourceRowsOf(sources []store.Source) []sourceEditRow {
	rows := make([]sourceEditRow, 0, len(sources)+1)
	for _, src := range sources {
		rows = append(rows, sourceEditRow{
			Key:         strconv.FormatInt(src.ID, 10),
			Title:       src.Title,
			Placeholder: src.FeedTitle,
			URL:         src.URL,
			SiteURL:     src.SiteURL,
			Folder:      src.Folder,
			Failed:      src.LastError,
		})
	}
	return append(rows, blankRow(0))
}

// folderNames lists the distinct folders in use, for the folder field's suggestions.
func folderNames(rows []sourceEditRow) []string {
	var out []string
	for _, r := range rows {
		if r.Folder != "" && !slices.Contains(out, r.Folder) {
			out = append(out, r.Folder)
		}
	}
	slices.Sort(out)
	return out
}

// readSourceRows reads the submitted table. It returns the rows as typed (to
// show again if anything is wrong), the edits to apply, and any problems.
// saved holds the feed's current sources, so rows can only refer to those.
func readSourceRows(form url.Values, saved []store.Source) (rows []sourceEditRow, edits []store.SourceEdit, problems []string) {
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

	seen := map[string]int{} // URL -> row number, for spotting duplicates
	for i, key := range keys {
		row := sourceEditRow{
			Key:     key,
			Title:   field("src_title", i),
			URL:     field("src_url", i),
			SiteURL: field("src_site", i),
			Folder:  cleanFolder(field("src_folder", i)),
			Remove:  slices.Contains(removed, key),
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

		blank := row.Title == "" && row.URL == "" && row.SiteURL == "" && row.Folder == ""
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
		rows = append(rows, row) // after checks, so a problem is marked on the row
		edits = append(edits, store.SourceEdit{ID: id, SourceFields: store.SourceFields{
			URL: row.URL, Title: row.Title, SiteURL: row.SiteURL, Folder: row.Folder,
		}})
	}

	// Keep a blank row at the end for the next source.
	if len(rows) == 0 || rows[len(rows)-1].URL != "" || rows[len(rows)-1].Remove {
		rows = append(rows, blankRow(len(keys)))
	}
	return rows, edits, problems
}

// cleanFolder normalises "News/ Local" to "News / Local".
func cleanFolder(s string) string {
	var parts []string
	for p := range strings.SplitSeq(s, "/") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, opml.FolderSep)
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
	var buf bytes.Buffer
	if err := opml.Write(&buf, f.Name, opml.FromSources(sources), time.Now()); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.opml"`, textutil.Slug(f.Name)))
	w.Write(buf.Bytes())
}
