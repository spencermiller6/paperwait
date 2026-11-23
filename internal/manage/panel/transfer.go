package panel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// newFeed is the target that makes a new feed, set up like this one.
const newFeed = "new"

// feedOption is a feed sources can be copied or moved to.
type feedOption struct {
	ID   int64
	Name string
}

// otherFeeds lists every feed but f.
func (s *Server) otherFeeds(r *http.Request, f store.Feed) ([]feedOption, error) {
	feeds, err := s.Store(r).ListFeeds(r.Context())
	if err != nil {
		return nil, err
	}
	var out []feedOption
	for _, other := range feeds {
		if other.ID != f.ID {
			out = append(out, feedOption{other.ID, other.Name})
		}
	}
	return out, nil
}

// transferSources copies or moves the ticked sources (or with "all" set,
// every one) to another feed, or to a new one set up like this one, which
// the browser goes to next. Otherwise it goes back where the form was.
func (s *Server) transferSources(w http.ResponseWriter, r *http.Request) {
	f, ok := s.FeedFromPath(w, r)
	if !ok {
		return
	}
	back := site.FeedPath(f)
	if r.FormValue("back") == "settings" {
		back += "/settings"
	}
	move := r.FormValue("action") == "move"
	verb := map[bool]string{false: "copy", true: "move"}[move]

	var ids []int64
	if r.FormValue("all") == "" {
		for _, raw := range r.Form["source"] {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				http.Error(w, "bad source", http.StatusBadRequest)
				return
			}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			site.RedirectErr(w, r, back, fmt.Sprintf("Tick the sources to %s first.", verb))
			return
		}
	}

	var to store.Feed
	var err error
	switch target := r.FormValue("to"); target {
	case newFeed:
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			site.RedirectErr(w, r, back, "Give the new feed a name.")
			return
		}
		to, err = s.Store(r).DuplicateFeed(r.Context(), f, name)
		if errors.Is(err, store.ErrExists) {
			site.RedirectErr(w, r, back, fmt.Sprintf("There's already a feed called %s.", name))
			return
		}
		back = site.FeedPath(to)
	default:
		id, perr := strconv.ParseInt(target, 10, 64)
		if perr != nil {
			site.RedirectErr(w, r, back, fmt.Sprintf("Choose a feed to %s them to.", verb))
			return
		}
		to, err = s.Store(r).GetFeedByID(r.Context(), id)
	}
	if errors.Is(err, store.ErrNotFound) {
		site.RedirectErr(w, r, back, "That feed is gone; reload the page.")
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}

	transfer := s.Store(r).CopySources
	if move {
		transfer = s.Store(r).MoveSources
	}
	res, err := transfer(r.Context(), f.ID, to.ID, ids)
	if errors.Is(err, store.ErrNotFound) {
		site.RedirectErr(w, r, back, "The feed changed; reload the page.")
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	done := map[bool]string{false: "Copied", true: "Moved"}[move]
	notice := fmt.Sprintf("%s %d %s to %s.", done, res.Done, plural(res.Done, "source", "sources"), to.Name)
	if n := len(res.Skipped); n > 0 {
		names := make([]string, n)
		for i, src := range res.Skipped {
			names[i] = src.DisplayName()
		}
		notice += fmt.Sprintf(" %s already has %s: %s.", to.Name, plural(n, "this one", "these"), strings.Join(names, ", "))
	}
	site.Redirect(w, r, back, notice)
}
