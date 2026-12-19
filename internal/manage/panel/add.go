package panel

import (
	"cmp"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// The add page (/add?url=…&title=…) takes a link from anywhere, such as a
// phone's share menu, a bookmarklet or the browser extension, which don't
// know the feeds. It saves the page for later, in a folder if one is given,
// or asks which feed and section the link goes in as a source, then opens
// that feed's add-source form with the link filled in, or its email source
// form named after the page.

// addForm is what the "add" template needs.
type addForm struct {
	URL     string
	Title   string     // the shared page's, to save it or name an email source
	Folder  string     // to save it in
	Folders []string   // every folder there is
	Default string     // the folder it goes in if none is named
	Places  []addPlace // every feed's sections
}

// addPlace is one section to offer, its value naming its feed and itself.
type addPlace struct {
	Value string // "feed:section"
	Label string // "Morning / Tech / Go"
}

// firstLink finds a web link in shared text, for apps that share a link in
// the text instead of as one.
var firstLink = regexp.MustCompile(`https?://[^\s<>"]+`)

func (s *Server) addPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	form := addForm{URL: strings.TrimSpace(q.Get("url")), Title: strings.TrimSpace(q.Get("title"))}
	if form.URL == "" {
		form.URL = firstLink.FindString(q.Get("text"))
	}
	s.renderAdd(w, r, form, "")
}

func (s *Server) renderAdd(w http.ResponseWriter, r *http.Request, form addForm, problem string) {
	folders, err := s.Store(r).ListFolders(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	form.Folders = nil
	for _, f := range folders {
		form.Folders = append(form.Folders, f.Name)
		if f.Default {
			form.Default = f.Name
		}
	}
	feeds, err := s.Store(r).ListFeeds(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	for _, f := range feeds {
		sections, err := s.Store(r).ListSections(r.Context(), f.ID)
		if err != nil {
			s.Fail(w, err)
			return
		}
		for _, o := range sectionOptions(sections) {
			form.Places = append(form.Places, addPlace{
				Value: strconv.FormatInt(f.ID, 10) + ":" + strconv.FormatInt(o.ID, 10), Label: f.Name + " / " + o.Label})
		}
	}
	s.render(w, r, "add", site.Page{Title: "Add a link", Nav: "feeds", Error: problem, Data: form})
}

// saveLink saves the page at a link for later, with what the page says about
// itself, and goes to it on the "Saved" page. The title it was shared with is
// used before the page's own; a page that can't be read is still saved, by
// that title or its link, from its site's domain. A link saved already stays
// as it is.
func (s *Server) saveLink(w http.ResponseWriter, r *http.Request) {
	form := addForm{URL: strings.TrimSpace(r.FormValue("url")), Title: strings.TrimSpace(r.FormValue("title")),
		Folder: strings.TrimSpace(r.FormValue("folder"))}
	u, err := url.Parse(form.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		s.renderAdd(w, r, form, "Give the address of a web page, starting with http:// or https://.")
		return
	}
	page, _ := s.Builder.Describe(r.Context(), form.URL)
	l := store.SavedLink{Link: form.URL, Title: cmp.Or(form.Title, page.Title, form.URL),
		Site: cmp.Or(page.Site, strings.TrimPrefix(u.Hostname(), "www.")), Summary: page.Description, Folder: form.Folder}
	id, err := s.Store(r).SaveLink(r.Context(), l)
	if err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, "/saved#saved-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// addTo opens the chosen feed's form for a new source, or for a new email
// source with "as=email", filled in from the add page.
func (s *Server) addTo(w http.ResponseWriter, r *http.Request) {
	feed, section, ok := strings.Cut(r.FormValue("place"), ":")
	if _, err := strconv.ParseInt(feed, 10, 64); !ok || err != nil {
		http.NotFound(w, r)
		return
	}
	path, q := "/feeds/"+feed+"/sources/new", url.Values{"section": {section}}
	if r.FormValue("as") == "email" {
		path += "-email"
		if t := strings.TrimSpace(r.FormValue("title")); t != "" {
			q.Set("title", t)
		}
	} else if u := strings.TrimSpace(r.FormValue("url")); u != "" {
		q.Set("url", u)
	}
	http.Redirect(w, r, path+"?"+q.Encode(), http.StatusSeeOther)
}
