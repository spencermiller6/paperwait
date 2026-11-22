package panel

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"myfeed/internal/reader/site"
)

// The add page (/add?url=…&title=…) takes a link from anywhere, such as a
// phone's share menu, a bookmarklet or the browser extension, which don't
// know the feeds. It asks which feed and section the source goes in, then
// opens that feed's add-source form with the link filled in, or its email
// source form named after the page.

// addForm is what the "add" template needs.
type addForm struct {
	URL    string
	Title  string     // the shared page's, to name an email source
	Places []addPlace // every feed's sections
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
	s.render(w, r, "add", site.Page{Title: "Add a source", Nav: "feeds", Data: form,
		Trail: trail([]site.Link{feedsCrumb}, "Add a source")})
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
