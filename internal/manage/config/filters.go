package config

import (
	"context"
	"fmt"
	"strings"

	"paperwait/internal/store"
)

// A Filter is a rule for which stories make it into editions. Every filter
// is listed once, in Config.Filters, and is available to every feed and
// source; On is whether it's on by default, and feeds and sources turn
// filters on or off for themselves by name with FilterChoices. See
// store.Filter.
type Filter struct {
	Name    string `json:"name"`
	Action  string `json:"action"` // "hide", "only" or "prefer"
	Field   string `json:"field"`  // "link", "title", "author" or "summary"
	Match   string `json:"match"`  // "contains", "prefix" (starts with) or "regex"
	Pattern string `json:"pattern"`
	On      bool   `json:"on"`
}

func filterOf(f store.Filter) Filter {
	return Filter{Name: f.Name, Action: f.Action, Field: f.Field, Match: f.Match, Pattern: f.Pattern, On: f.Enabled}
}

func (f Filter) store() store.Filter {
	return store.Filter{Name: f.Name, Action: f.Action, Field: f.Field, Match: f.Match, Pattern: f.Pattern, Enabled: f.On}
}

// checkFilters normalizes a list of filters and lists what's wrong with them.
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

// choose sets a choice by name, replacing one whose name differs only in case.
func choose(choices *map[string]bool, name string, on bool) {
	if *choices == nil {
		*choices = map[string]bool{}
	}
	for k := range *choices {
		if strings.EqualFold(k, name) {
			delete(*choices, k)
		}
	}
	(*choices)[name] = on
}

// eachSource calls fn for every source in a feed, sections included.
func eachSource(sources []Source, sections []Section, fn func(*Source)) {
	for i := range sources {
		fn(&sources[i])
	}
	for i := range sections {
		eachSource(sections[i].Sources, sections[i].Sections, fn)
	}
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

// find returns the saved filter with a name, ignoring case.
func (fi *filterImport) find(name string) (store.Filter, bool) {
	for _, f := range fi.saved {
		if strings.EqualFold(f.Name, name) {
			return f, true
		}
	}
	return store.Filter{}, false
}

// checkChoices reports choices about filters that won't exist: neither in the
// file nor already saved.
func (fi *filterImport) checkChoices(cfg Config) []string {
	var problems []string
	known := map[string]bool{}
	for _, f := range cfg.Filters {
		known[strings.ToLower(f.Name)] = true
	}
	for _, f := range fi.saved {
		known[strings.ToLower(f.Name)] = true
	}
	check := func(where string, choices map[string]bool) {
		for name := range choices {
			if !known[strings.ToLower(name)] {
				problems = append(problems, fmt.Sprintf("%s: there's no filter %q", where, name))
			}
		}
	}
	for _, fc := range cfg.Feeds {
		where := fmt.Sprintf("feed %q", fc.Name)
		check(where, fc.FilterChoices)
		eachSource(fc.Sources, fc.Sections, func(src *Source) {
			check(where+": source "+src.URL, src.FilterChoices)
		})
	}
	return problems
}

// saveFilters adds or updates filters, matched by name.
func (fi *filterImport) saveFilters(ctx context.Context, filters []Filter) error {
	for _, f := range filters {
		sf := f.store()
		if saved, ok := fi.find(f.Name); ok {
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

// resolve turns named choices into IDs.
func (fi *filterImport) resolve(choices map[string]bool) store.Choices {
	out := store.Choices{}
	for name, on := range choices {
		if f, ok := fi.find(name); ok {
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

// importSources finishes a feed's sources once they're all saved: the titles
// they report (until fetched) and their filter choices.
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
	eachSource(fc.Sources, fc.Sections, func(sc *Source) {
		if err != nil || len(sc.FilterChoices) == 0 {
			return
		}
		src := byURL[sc.URL]
		err = fi.st.SetSourceChoices(ctx, src.ID, merge(saved[src.ID], fi.resolve(sc.FilterChoices)))
	})
	return err
}
