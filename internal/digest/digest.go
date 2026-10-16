// Package digest assembles pending items into a newspaper-style edition and renders it.
package digest

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	htmltemplate "html/template"
	"strings"
	texttemplate "text/template"
	"time"

	"myfeed/internal/deliver"
	"myfeed/internal/store"
	"myfeed/internal/textutil"
)

//go:embed templates/*
var templates embed.FS

var (
	htmlTmpl = htmltemplate.Must(htmltemplate.ParseFS(templates, "templates/digest.html.tmpl"))
	textTmpl = texttemplate.Must(texttemplate.New("digest.txt.tmpl").
			Funcs(texttemplate.FuncMap{"upper": strings.ToUpper}).
			ParseFS(templates, "templates/digest.txt.tmpl"))
)

const summaryLen = 300

type Options struct {
	MaxAge       time.Duration // ignore items published longer ago than this
	MaxPerSource int           // cap per source so one chatty source can't dominate
	Now          time.Time     // defaults to time.Now()
}

func (o Options) withDefaults() Options {
	if o.MaxAge <= 0 {
		o.MaxAge = 72 * time.Hour
	}
	if o.MaxPerSource <= 0 {
		o.MaxPerSource = 10
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

// Entry is one story in a section, with display strings precomputed.
type Entry struct {
	Title   string
	Link    string
	Summary string
	Meta    string // "Author · Sep 19, 08:15"
}

// Section groups the entries of one source.
type Section struct {
	Source  string
	Entries []Entry
}

// Digest is a single edition of a feed.
type Digest struct {
	Feed      store.Feed
	Date      string
	Created   time.Time
	Sections  []Section
	ItemIDs   []int64 // every item included, so they can be marked delivered
	itemCount int
}

func (d *Digest) Empty() bool { return d.itemCount == 0 }

// Build collects the feed's pending items into a Digest.
func Build(ctx context.Context, st *store.Store, feed store.Feed, opt Options) (*Digest, error) {
	opt = opt.withDefaults()
	loc, err := time.LoadLocation(feed.Timezone)
	if err != nil {
		loc = time.UTC
	}
	items, err := st.PendingItems(ctx, feed.ID, opt.Now.Add(-opt.MaxAge))
	if err != nil {
		return nil, err
	}

	d := &Digest{
		Feed:    feed,
		Date:    opt.Now.In(loc).Format("Monday, 2 January 2006"),
		Created: opt.Now.In(loc),
	}
	var current *Section
	var currentSource int64
	for _, it := range items {
		if current == nil || it.SourceID != currentSource {
			d.Sections = append(d.Sections, Section{Source: it.SourceName})
			current = &d.Sections[len(d.Sections)-1]
			currentSource = it.SourceID
		}
		if len(current.Entries) >= opt.MaxPerSource {
			continue
		}
		current.Entries = append(current.Entries, Entry{
			Title:   it.Title,
			Link:    it.Link,
			Summary: textutil.Truncate(it.Summary, summaryLen),
			Meta:    meta(it, loc),
		})
		d.ItemIDs = append(d.ItemIDs, it.ID)
		d.itemCount++
	}
	return d, nil
}

func meta(it store.Item, loc *time.Location) string {
	when := it.PublishedAt.In(loc).Format("Jan 2, 15:04")
	if it.Author != "" {
		return it.Author + " · " + when
	}
	return when
}

// Subject is the title used for the email subject line and HTML <title>.
func (d *Digest) Subject() string {
	return fmt.Sprintf("%s — %s", d.Feed.Name, d.Date)
}

// Render produces the delivery-ready message.
func (d *Digest) Render() (deliver.Message, error) {
	view := struct {
		Feed     string
		Subject  string
		Date     string
		Count    int
		Sections []Section
	}{d.Feed.Name, d.Subject(), d.Date, d.itemCount, d.Sections}

	var htmlBuf, textBuf bytes.Buffer
	if err := htmlTmpl.Execute(&htmlBuf, view); err != nil {
		return deliver.Message{}, fmt.Errorf("render html: %w", err)
	}
	if err := textTmpl.Execute(&textBuf, view); err != nil {
		return deliver.Message{}, fmt.Errorf("render text: %w", err)
	}
	return deliver.Message{
		Feed:    d.Feed.Name,
		Subject: d.Subject(),
		HTML:    htmlBuf.String(),
		Text:    textBuf.String(),
		Created: d.Created,
	}, nil
}
