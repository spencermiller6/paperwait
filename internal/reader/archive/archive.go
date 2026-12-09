// Package archive is the reader's web pages: every feed's latest edition,
// a feed's editions, an edition itself or one section or source of it,
// rendered as it's read, and the stories saved from them.
package archive

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/builder"
	"paperwait/internal/builder/schedule"
	"paperwait/internal/reader"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// A feed's editions are the blocks of its schedule that have ended, from
// the one its oldest stored story falls in. Each is rendered from the
// stored stories with the feed's settings as they are when it's read, so
// nothing about an edition is kept, and nothing shows when its stories
// were fetched.

//go:embed templates/*
var templates embed.FS

var (
	editionsPage = site.Parse("editions", templates, "templates/editions.html.tmpl")
	savedPage    = site.Parse("saved", templates, "templates/saved.html.tmpl")
	editionPage  = site.Parse("edition", templates, "templates/edition.html.tmpl")
)

// A Server serves the reader's pages.
type Server struct {
	site.Site
	Builder *builder.Builder
	Deliver *deliver.Deliverer // for sending a feed's latest edition again; nil sends nothing
}

// Register adds the reader's pages to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /editions", s.editions)
	mux.HandleFunc("GET /feeds/{id}/latest", s.latest)
	mux.HandleFunc("POST /feeds/{id}/latest/send", s.sendLatest)
	mux.HandleFunc("GET /feeds/{id}/editions", s.feedEditions)
	mux.HandleFunc("GET /feeds/{id}/editions/{block}", s.edition(""))
	mux.HandleFunc("GET /feeds/{id}/editions/{block}/sections/{part}", s.edition("sections"))
	mux.HandleFunc("GET /feeds/{id}/editions/{block}/sources/{part}", s.edition("sources"))
	mux.HandleFunc("GET /saved", s.saved)
	mux.HandleFunc("POST /saved/{id}/folder", s.fileSaved)
	mux.HandleFunc("POST /saved/folders", s.newFolder)
	mux.HandleFunc("POST /saved/folders/{id}/rename", s.renameFolder)
	mux.HandleFunc("POST /saved/folders/{id}/delete", s.deleteFolder)
	mux.HandleFunc("POST /saved/folders/{id}/move", s.moveFolder)
	mux.HandleFunc("POST /saved/{id}/remove", s.removeSaved)
	mux.HandleFunc("POST /saved/move", s.moveSaved)
	mux.HandleFunc("POST /saved/ticked", s.tickedSaved)
	mux.HandleFunc("POST /stories/{id}/save", s.saveStory)
}

// editionsPageSize is how many editions a page of a feed's has.
const editionsPageSize = 30

// blockFormat names a block in an edition's address, by the run that ends
// it, in UTC so it's never ambiguous.
const blockFormat = "2006-01-02T15:04Z"

// EditionPath is the address of f's edition of the block ending at end, on
// the web UI.
func EditionPath(f store.Feed, end time.Time) string {
	return site.FeedPath(f) + "/editions/" + end.UTC().Format(blockFormat)
}

// partPath is the address of the edition of just one section or source
// (kind "sections" or "sources") of the block ending at end.
func partPath(f store.Feed, end time.Time, kind string, id int64) string {
	return EditionPath(f, end) + "/" + kind + "/" + strconv.FormatInt(id, 10)
}

// editionView is one edition in a list.
type editionView struct {
	URL  string
	Feed string
	Date string // "Friday, October 16, 2026", in the account's chosen order
	Time string // "06:00", on its chosen clock
	All  string // the feed's editions, in its menu on the list of every feed's latest
	Send string // where its menu posts to email it, if the server sends email
	at   time.Time
	feed store.Feed
}

func editionViewOf(dates reader.Dates, f store.Feed, end time.Time) editionView {
	at := end.In(site.Location(f.Timezone))
	return editionView{URL: EditionPath(f, end), Feed: f.Name, Date: dates.Date(at), Time: dates.Time(at), at: end, feed: f}
}

// archivePage is what the "editions" template needs: every feed's latest
// edition, or one feed's editions.
type archivePage struct {
	Feeds    []editionView
	Feed     *feedHeader // the feed whose editions are listed
	Editions []editionView
	Older    string // the feed's next page back, if there is one
	Newest   bool   // a page other than the feed's first, which links back to it
}

// home sends the site's address on to the account's chosen home page.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	set, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, site.HomePath(set.Home), http.StatusSeeOther)
}

// editions lists every feed's latest edition, the newest first.
func (s *Server) editions(w http.ResponseWriter, r *http.Request) {
	latest, err := s.latestEditions(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	data := archivePage{Feeds: latest}
	for i, v := range data.Feeds {
		data.Feeds[i].All = site.FeedPath(v.feed) + "/editions"
		if s.Deliver.Emails() {
			data.Feeds[i].Send = site.FeedPath(v.feed) + "/latest/send"
		}
	}
	s.Render(w, r, editionsPage, site.Page{Title: "Editions", Nav: "editions", Data: data, Sidebar: sidebarOf(latest, 0)})
}

// latestEditions is every feed's latest edition, the newest first; feeds
// whose latest came out together keep the feeds page's order.
func (s *Server) latestEditions(r *http.Request) ([]editionView, error) {
	feeds, err := s.Store(r).ListFeeds(r.Context())
	if err != nil {
		return nil, err
	}
	dates, err := s.Dates(r)
	if err != nil {
		return nil, err
	}
	var out []editionView
	now := time.Now()
	for _, f := range feeds {
		if _, last, ok, err := s.Builder.Blocks(r.Context(), f, now); err != nil {
			return nil, err
		} else if ok {
			out = append(out, editionViewOf(dates, f, last))
		}
	}
	slices.SortStableFunc(out, func(a, b editionView) int { return b.at.Compare(a.at) })
	return out, nil
}

// sidebarOf lists the latest editions in the sidebar, marking the one of
// the feed with the ID feed, if any.
func sidebarOf(latest []editionView, feed int64) *site.Pages {
	side := &site.Pages{}
	for _, v := range latest {
		side.Links = append(side.Links, site.PageLink{URL: v.URL, Name: v.Feed, Here: v.feed.ID == feed})
	}
	return side
}

// feedEditions lists a feed's editions, newest first, a page at a time:
// ?before= is the block a page goes back from.
func (s *Server) feedEditions(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	first, last, ok, err := s.Builder.Blocks(r.Context(), f, time.Now())
	if err != nil {
		s.Fail(w, err)
		return
	}
	latest, err := s.latestEditions(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	dates, err := s.Dates(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	data := archivePage{Feed: headerOf(dates, f)}
	if raw := r.URL.Query().Get("before"); raw != "" {
		before, err := time.Parse(blockFormat, raw)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		last, data.Newest = schedule.Prev(f.Schedule, f.Timezone, before), true
	}
	for end := last; ok && !end.IsZero() && !end.Before(first); end = schedule.Prev(f.Schedule, f.Timezone, end) {
		if len(data.Editions) == editionsPageSize {
			data.Older = site.FeedPath(f) + "/editions?before=" + data.Editions[len(data.Editions)-1].at.UTC().Format(blockFormat)
			break
		}
		data.Editions = append(data.Editions, editionViewOf(dates, f, end))
	}
	s.Render(w, r, editionsPage, site.Page{Title: f.Name + " editions", Nav: "editions", Data: data, Sidebar: sidebarOf(latest, f.ID)})
}

// feedHeader heads a feed's editions.
type feedHeader struct {
	ID       int64
	Name     string
	Describe string // its schedule in words
	Next     string // when its next edition comes out
}

func headerOf(dates reader.Dates, f store.Feed) *feedHeader {
	next := dates.DayTime(schedule.Next(f.Schedule, f.Timezone, time.Now()).In(site.Location(f.Timezone)))
	return &feedHeader{ID: f.ID, Name: f.Name, Describe: schedule.Describe(f.Schedule, dates.Clock), Next: next}
}

// latest opens the feed's latest edition.
func (s *Server) latest(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	_, last, ok, err := s.Builder.Blocks(r.Context(), f, time.Now())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if !ok {
		dates, err := s.Dates(r)
		if err != nil {
			s.Fail(w, err)
			return
		}
		site.Redirect(w, r, site.FeedPath(f), "No editions yet. The first comes out "+headerOf(dates, f).Next+".")
		return
	}
	http.Redirect(w, r, EditionPath(f, last), http.StatusSeeOther)
}

// sendLatest emails the feed's latest edition now, whatever the feed's
// delivery, and whether or not it was sent already. It comes back to the
// Editions page.
func (s *Server) sendLatest(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	back := "/editions"
	_, last, ok, err := s.Builder.Blocks(r.Context(), f, time.Now())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if !ok {
		site.RedirectErr(w, r, back, f.Name+" has no editions yet.")
		return
	}
	if !s.Deliver.Emails() {
		site.RedirectErr(w, r, back, "Sending email isn't set up on the server.")
		return
	}
	err = s.Deliver.Email(r.Context(), f, last)
	if errors.Is(err, deliver.ErrEmpty) {
		site.RedirectErr(w, r, back, f.Name+"'s latest edition has nothing in it to send.")
		return
	} else if err != nil {
		s.Log.Error("sending the latest edition failed", "feed", f.Name, "err", err)
		site.RedirectErr(w, r, back, "Couldn't send "+f.Name+"'s latest edition: "+err.Error())
		return
	}
	site.Redirect(w, r, back, "Sent "+f.Name+"'s latest edition.")
}

// edition renders a feed's edition of one of its blocks, or with kind
// "sections" or "sources" of one section or source in it, with links to the
// same either side: the blocks next to it, or with SkipEmpty set the nearest
// ones with something in them. Its headings link to their own sections' and sources'
// editions.
func (s *Server) edition(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.serveEdition(w, r, kind) }
}

func (s *Server) serveEdition(w http.ResponseWriter, r *http.Request, kind string) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	end, err := time.Parse(blockFormat, r.PathValue("block"))
	if err != nil || !builder.IsRun(f, end) {
		http.NotFound(w, r)
		return
	}
	var part reader.Part
	if kind != "" {
		id, err := strconv.ParseInt(r.PathValue("part"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if kind == "sections" {
			part.SectionID = id
		} else {
			part.SourceID = id
		}
	}
	first, last, ok, err := s.Builder.Blocks(r.Context(), f, time.Now())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if !ok || end.Before(first) || end.After(last) {
		http.NotFound(w, r)
		return
	}
	d, err := reader.BuildPart(r.Context(), s.Store(r), f, end, part)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	// pathAt is the address of this page in the block ending at at.
	pathAt := func(at time.Time) string { return EditionPath(f, at) }
	if kind != "" {
		id := part.SectionID + part.SourceID
		pathAt = func(at time.Time) string { return partPath(f, at, kind, id) }
	}
	linkTo := func(k string, current int64) func(int64) string {
		return func(id int64) string {
			if id == current {
				return "" // the page it's on
			}
			return partPath(f, end, k, id)
		}
	}
	d.Link(linkTo("sections", part.SectionID), linkTo("sources", part.SourceID))
	saved, err := s.Store(r).SavedItems(r.Context(), f.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	folders, err := s.Store(r).ListFolders(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	names, _ := folderNames(folders)
	settings, err := s.Store(r).GetSettings(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	draw, err := site.Drawer(editionPage, settings)
	if err != nil {
		s.Fail(w, err)
		return
	}
	err = d.Act(func(e reader.Entry) (template.HTML, string, error) {
		a := storyActions{Title: e.Title,
			Save: "/stories/" + strconv.FormatInt(e.ID, 10) + "/save?" + url.Values{"back": {r.URL.Path}}.Encode()}
		folder, saved := saved[e.ID]
		if saved {
			a.Pick = r.URL.Query().Get("pick") == strconv.FormatInt(e.ID, 10)
			a.State = "Saved"
			// With only the default folder, which one isn't worth saying.
			if len(names) > 1 {
				a.State, a.Folder = "Saved in "+folder, folder
			}
			var err error
			if a.Menu, err = (reader.FolderMenu{Action: a.Save, Current: folder, Folders: names, Unsave: true}).HTML(); err != nil {
				return "", "", err
			}
		}
		html, err := draw("story-actions", a)
		// Pinned, Save says where the story is itself.
		note := a.State
		if slices.Contains(settings.Pinned, "save") {
			note = ""
		}
		return html, note, err
	})
	if err != nil {
		s.Fail(w, err)
		return
	}
	step := func(at time.Time) *reader.Step {
		return &reader.Step{URL: pathAt(at), Label: reader.DatesOf(settings).DayTime(at.In(site.Location(f.Timezone)))}
	}
	prev, next := schedule.Prev(f.Schedule, f.Timezone, end), schedule.Next(f.Schedule, f.Timezone, end)
	if settings.SkipEmpty {
		if prev, err = reader.Nearest(r.Context(), s.Store(r), f, end, part, true); err == nil {
			next, err = reader.Nearest(r.Context(), s.Store(r), f, end, part, false)
		}
		if err != nil {
			s.Fail(w, err)
			return
		}
	}
	var older, newer *reader.Step
	if !prev.IsZero() && !prev.Before(first) {
		older = step(prev)
	}
	if !next.IsZero() && !next.After(last) {
		newer = step(next)
	}
	// Its parents are in the masthead: the feed's name goes to its editions,
	// and on one section's or source's, the date to the whole edition.
	whole := ""
	if kind != "" {
		whole = EditionPath(f, end)
	}
	d.Around(site.FeedPath(f)+"/editions", whole, older, newer)
	content, err := d.Content()
	if err != nil {
		s.Fail(w, err)
		return
	}
	// The sidebar lists every feed's latest edition, with this one's
	// sections under its feed.
	latest, err := s.latestEditions(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.Render(w, r, editionPage, site.Page{Title: d.Subject(), Nav: "editions", Sidebar: sidebarOf(latest, f.ID),
		Data: struct{ Content template.HTML }{content}})
}

// storyActions are what can be done with a story in an edition.
type storyActions struct {
	Title  string
	Save   string        // where Save posts to
	State  string        // where it stands once saved: "Saved", or "Saved in" its folder
	Folder string        // the folder it's in, if there's more than one to be in
	Menu   template.HTML // its folder menu, once saved
	Pick   bool          // whether the menu opens as the page loads: it's just been saved
}

// folderNames returns the folders' names in order, and the default's.
func folderNames(folders []store.Folder) (names []string, unsorted string) {
	for _, f := range folders {
		names = append(names, f.Name)
		if f.Default {
			unsorted = f.Name
		}
	}
	return names, unsorted
}

// savedGroup is the stories in one folder, the most recently saved first.
// The Saved page has each folder in order, even with nothing in it. With
// only the default folder, it has no heading, as if there were no folders.
type savedGroup struct {
	Folder      string
	ID          int64 // the folder's
	Default     bool  // can't be deleted
	Headed      bool
	First, Last bool // in the order, so can't move up or down
	Stories     []savedView
	// DeleteConfirm asks before deleting the folder, saying where its
	// stories go.
	DeleteConfirm string
}

// savedView is one saved story on the Saved page.
type savedView struct {
	ID      int64
	Title   string
	Link    string
	Summary string
	Meta    string        // "Source · Author · Sep 19, 08:15"
	Menu    template.HTML // to move it to another folder
	Remove  string        // where its Remove button posts to
}

// saved lists the saved stories in their folders.
func (s *Server) saved(w http.ResponseWriter, r *http.Request) {
	stories, err := s.Store(r).ListSaved(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	folders, err := s.Store(r).ListFolders(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	dates, err := s.Dates(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	names, unsorted := folderNames(folders)
	groups := make([]savedGroup, len(folders))
	byFolder := map[string]int{}
	for i, f := range folders {
		byFolder[f.Name] = i
		groups[i] = savedGroup{Folder: f.Name, ID: f.ID, Default: f.Default, Headed: len(folders) > 1,
			First: i == 0, Last: i == len(folders)-1,
			DeleteConfirm: fmt.Sprintf("Delete the %s folder? Its stories move to %s.", f.Name, unsorted)}
	}
	for _, st := range stories {
		meta := st.SourceName
		if st.Author != "" {
			meta += " · " + st.Author
		}
		meta += " · " + dates.DateTime(st.PublishedAt.In(site.Location(st.Timezone)))
		id := strconv.FormatInt(st.ID, 10)
		m := reader.FolderMenu{Action: "/saved/" + id + "/folder", Current: st.Folder, Folders: names}
		menu, err := m.HTML()
		if err != nil {
			s.Fail(w, err)
			return
		}
		g := &groups[byFolder[st.Folder]]
		g.Stories = append(g.Stories, savedView{ID: st.ID, Title: st.Title, Link: st.Link,
			Summary: reader.Excerpt(st.Summary), Meta: meta, Menu: menu, Remove: "/saved/" + id + "/remove"})
	}
	s.Render(w, r, savedPage, site.Page{Title: "Saved", Nav: "saved", Data: groups})
}

// newFolder makes a folder on the Saved page, with nothing in it yet.
func (s *Server) newFolder(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		site.RedirectErr(w, r, "/saved", "Give the folder a name.")
		return
	}
	f, err := s.Store(r).MakeFolder(r.Context(), name)
	if err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, "/saved#folder-"+strconv.FormatInt(f.ID, 10), http.StatusSeeOther)
}

// renameFolder renames a folder, unless another has the name.
func (s *Server) renameFolder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	back := "/saved#folder-" + strconv.FormatInt(id, 10)
	if name == "" {
		site.RedirectErr(w, r, back, "Give the folder a name.")
		return
	}
	err = s.Store(r).RenameFolder(r.Context(), id, name)
	if errors.Is(err, store.ErrExists) {
		site.RedirectErr(w, r, back, "There's a folder called "+name+" already.")
		return
	} else if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// deleteFolder deletes a folder, putting its stories in the default one.
func (s *Server) deleteFolder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	err = s.Store(r).DeleteFolder(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, "/saved", http.StatusSeeOther)
}

// moveFolder moves a folder up or down the Saved page.
func (s *Server) moveFolder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	err = s.Store(r).MoveFolder(r.Context(), id, r.FormValue("dir") == "up")
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, "/saved#folder-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// fileSaved moves a story on the Saved page to another folder.
func (s *Server) fileSaved(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	err = s.Store(r).FileSaved(r.Context(), id, strings.TrimSpace(r.FormValue("folder")))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, "/saved#saved-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// removeSaved removes a story from the Saved page.
func (s *Server) removeSaved(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.Store(r).RemoveSaved(r.Context(), id); err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, "/saved", http.StatusSeeOther)
}

// moveSaved puts a saved story dragged on the Saved page in its new place:
// its folder, and the story it's now before, if any.
func (s *Server) moveSaved(w http.ResponseWriter, r *http.Request) {
	var ids [3]int64
	for i, name := range []string{"item", "group", "before"} {
		raw := r.FormValue(name)
		if raw == "" && name == "before" {
			continue
		}
		var err error
		if ids[i], err = strconv.ParseInt(raw, 10, 64); err != nil {
			http.Error(w, "bad "+name, http.StatusBadRequest)
			return
		}
	}
	err := s.Store(r).MoveSaved(r.Context(), ids[0], ids[1], ids[2])
	if errors.Is(err, store.ErrNotFound) {
		// Changed in another tab; the page reloads to show what's there now.
		http.Error(w, "Saved stories changed; reload the page.", http.StatusConflict)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// tickedSaved moves the stories ticked on the Saved page to a folder, or
// with action=remove removes them.
func (s *Server) tickedSaved(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	var ids []int64
	for _, raw := range r.PostForm["story"] {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			http.Error(w, "bad story", http.StatusBadRequest)
			return
		}
		ids = append(ids, id)
	}
	remove := r.PostFormValue("action") == "remove"
	if len(ids) == 0 {
		verb := "move"
		if remove {
			verb = "remove"
		}
		site.RedirectErr(w, r, "/saved", "Select the stories to "+verb+" first.")
		return
	}
	folder := strings.TrimSpace(r.PostFormValue("folder"))
	for _, id := range ids {
		var err error
		if remove {
			err = s.Store(r).RemoveSaved(r.Context(), id)
		} else {
			err = s.Store(r).FileSaved(r.Context(), id, folder)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.Fail(w, err)
			return
		}
	}
	http.Redirect(w, r, "/saved", http.StatusSeeOther)
}

// saveStory saves a story from an edition, or with saved=0 unsaves it, then
// goes back to it in the page ?back= names. Given a folder ("" for the default),
// it's saved in that folder, or moved there if it's saved already.
func (s *Server) saveStory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Saved with a press of Save, not into a folder, the story's folder menu
	// can open as it comes back, as the settings say.
	pick := false
	if r.FormValue("saved") == "0" {
		err = s.Store(r).UnsaveStory(r.Context(), id)
	} else {
		folder := strings.TrimSpace(r.PostFormValue("folder"))
		var added bool
		if added, err = s.Store(r).SaveStory(r.Context(), id, folder); err == nil && !added && r.PostForm.Has("folder") {
			err = s.Store(r).FileStory(r.Context(), id, folder)
		}
		if err == nil && added && !r.PostForm.Has("folder") {
			var set store.Settings
			set, err = s.Store(r).GetSettings(r.Context())
			pick = set.PickFolder == "on"
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	// Only back to a page of this site.
	back := r.URL.Query().Get("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.HasPrefix(back, "/\\") {
		back = "/saved"
	}
	if pick {
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
		}
		back += sep + "pick=" + strconv.FormatInt(id, 10)
	}
	http.Redirect(w, r, back+"#story-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}
