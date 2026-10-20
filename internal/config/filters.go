package config

import (
	"context"
	"fmt"
	"strings"

	"myfeed/internal/store"
)

// A Filter is a rule for which stories make it into editions, belonging to
// everything (Config.Filters), a feed or a source. On is whether it's on
// there; see store.Filter.
type Filter struct {
	Name    string `json:"name"`
	Action  string `json:"action"` // "hide" or "only"
	Field   string `json:"field"`  // "link" or "title"
	Match   string `json:"match"`  // "contains" or "prefix" (starts with)
	Pattern string `json:"pattern"`
	On      bool   `json:"on"`
}

func filterOf(f store.Filter) Filter {
	return Filter{Name: f.Name, Action: f.Action, Field: f.Field, Match: f.Match, Pattern: f.Pattern, On: f.Enabled}
}

func (f Filter) store() store.Filter {
	return store.Filter{Name: f.Name, Action: f.Action, Field: f.Field, Match: f.Match, Pattern: f.Pattern, Enabled: f.On}
}

// checkFilters normalises a list of filters belonging to one place and lists
// what's wrong with them.
func checkFilters(where string, filters []Filter) []string {
	var problems []string
	seen := map[string]bool{}
	for i := range filters {
		f := &filters[i]
		f.Name, f.Pattern = strings.TrimSpace(f.Name), strings.TrimSpace(f.Pattern)
		if err := f.store().Check(); err != nil {
			problems = append(problems, fmt.Sprintf("%s: filter %q: %v", where, f.Name, err))
		}
		if key := strings.ToLower(f.Name); seen[key] {
			problems = append(problems, fmt.Sprintf("%s: filter %q is listed twice", where, f.Name))
		} else {
			seen[key] = true
		}
	}
	return problems
}

// filterImport applies a configuration's filters and filter choices, knowing
// what the store already has.
type filterImport struct {
	st    *store.Store
	saved []store.Filter
}

func newFilterImport(ctx context.Context, st *store.Store) (*filterImport, error) {
	saved, err := st.ListFilters(ctx)
	return &filterImport{st: st, saved: saved}, err
}

// find returns the saved filter with a name in a place, ignoring case.
func (fi *filterImport) find(feedID, sourceID int64, name string) (store.Filter, bool) {
	for _, f := range fi.saved {
		if f.FeedID == feedID && f.SourceID == sourceID && strings.EqualFold(f.Name, name) {
			return f, true
		}
	}
	return store.Filter{}, false
}

// checkChoices reports choices about filters that won't exist: neither in the
// file nor already saved. feedIDs has the IDs of feeds that exist already.
func (fi *filterImport) checkChoices(cfg Config, feedIDs map[string]int64) []string {
	var problems []string
	shared := map[string]bool{}
	for _, f := range cfg.Filters {
		shared[strings.ToLower(f.Name)] = true
	}
	for _, f := range fi.saved {
		if f.Shared() {
			shared[strings.ToLower(f.Name)] = true
		}
	}
	for _, fc := range cfg.Feeds {
		own := map[string]bool{}
		for _, f := range fc.Filters {
			own[strings.ToLower(f.Name)] = true
		}
		if id := feedIDs[fc.Name]; id != 0 {
			for _, f := range fi.saved {
				if f.FeedID == id {
					own[strings.ToLower(f.Name)] = true
				}
			}
		}
		check := func(where string, choices map[string]bool, known map[string]bool, kind string) {
			for name := range choices {
				if !known[strings.ToLower(name)] {
					problems = append(problems, fmt.Sprintf("%s: there's no %s filter %q", where, kind, name))
				}
			}
		}
		where := fmt.Sprintf("feed %q", fc.Name)
		check(where, fc.FilterChoices, shared, "shared")
		walkSources(fc.Sources, fc.Sections, func(src Source) {
			check(where+": source "+src.URL, src.FilterChoices, shared, "shared")
			check(where+": source "+src.URL, src.FeedFilterChoices, own, "feed")
		})
	}
	return problems
}

// saveFilters adds or updates filters in one place, matched by name.
func (fi *filterImport) saveFilters(ctx context.Context, feedID, sourceID int64, filters []Filter) error {
	for _, f := range filters {
		sf := f.store()
		sf.FeedID, sf.SourceID = feedID, sourceID
		if saved, ok := fi.find(feedID, sourceID, f.Name); ok {
			sf.ID = saved.ID
		}
		saved, err := fi.st.SaveFilter(ctx, sf)
		if err != nil {
			return fmt.Errorf("filter %q: %w", f.Name, err)
		}
		if sf.ID == 0 {
			fi.saved = append(fi.saved, saved)
		}
	}
	return nil
}

// resolve turns named choices into IDs: shared ones, and a feed's own.
func (fi *filterImport) resolve(feedID int64, shared, feeds map[string]bool) store.Choices {
	out := store.Choices{}
	for name, on := range shared {
		if f, ok := fi.find(0, 0, name); ok {
			out[f.ID] = on
		}
	}
	for name, on := range feeds {
		if f, ok := fi.find(feedID, 0, name); ok {
			out[f.ID] = on
		}
	}
	return out
}

// merge adds the file's choices to saved ones, since importing never takes
// a choice away.
func merge(saved, file store.Choices) store.Choices {
	out := store.Choices{}
	for id, on := range saved {
		out[id] = on
	}
	for id, on := range file {
		out[id] = on
	}
	return out
}

// walkSources calls fn for every source in a feed, sections included.
func walkSources(sources []Source, sections []Section, fn func(Source)) {
	for _, src := range sources {
		fn(src)
	}
	for _, sec := range sections {
		walkSources(sec.Sources, sec.Sections, fn)
	}
}

// importSources finishes a feed's sources once they're all saved: the titles
// they report (until fetched), their own filters and their filter choices.
func (fi *filterImport) importSources(ctx context.Context, f store.Feed, fc Feed, feedTitles map[string]string) error {
	sources, err := fi.st.ListSources(ctx, f.ID)
	if err != nil {
		return err
	}
	byURL := map[string]store.Source{}
	for _, src := range sources {
		byURL[src.URL] = src
		if title := feedTitles[src.URL]; title != "" {
			if err := fi.st.SuggestFeedTitle(ctx, src.ID, title); err != nil {
				return err
			}
		}
	}
	saved, err := fi.st.SourceChoices(ctx, f.ID)
	if err != nil {
		return err
	}
	walkSources(fc.Sources, fc.Sections, func(sc Source) {
		if err != nil {
			return
		}
		src := byURL[sc.URL]
		if err = fi.saveFilters(ctx, 0, src.ID, sc.Filters); err != nil {
			return
		}
		if len(sc.FilterChoices) > 0 || len(sc.FeedFilterChoices) > 0 {
			err = fi.st.SetSourceChoices(ctx, src.ID, merge(saved[src.ID], fi.resolve(f.ID, sc.FilterChoices, sc.FeedFilterChoices)))
		}
	})
	return err
}
