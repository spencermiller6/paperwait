// Package deliver defines how a rendered digest reaches the reader.
//
// File writes digests to disk. An email implementation can be added later by
// satisfying Deliverer; nothing else in the program needs to change.
package deliver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"myfeed/internal/textutil"
)

// Message is a rendered digest, independent of how it is delivered.
type Message struct {
	Feed    string
	Subject string
	HTML    string
	Text    string // plain-text alternative
	Created time.Time
}

// Deliverer sends a message somewhere and reports where it went
// (a file path, a recipient address, ...).
type Deliverer interface {
	Deliver(ctx context.Context, m Message) (destination string, err error)
}

// File writes each digest to <Dir>/<feed-slug>/<timestamp>.{html,txt}.
type File struct {
	Dir string
}

func (f File) Deliver(_ context.Context, m Message) (string, error) {
	dir := filepath.Join(f.Dir, textutil.Slug(m.Feed))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	base := filepath.Join(dir, m.Created.Format("2006-01-02-1504"))
	if err := os.WriteFile(base+".txt", []byte(m.Text), 0o644); err != nil {
		return "", fmt.Errorf("write text digest: %w", err)
	}
	htmlPath := base + ".html"
	if err := os.WriteFile(htmlPath, []byte(m.HTML), 0o644); err != nil {
		return "", fmt.Errorf("write html digest: %w", err)
	}
	return htmlPath, nil
}

// A Remover can take back what it delivered, for when an edition is deleted.
type Remover interface {
	Remove(destination string) error
}

// Remove deletes an edition's HTML and text files. It only touches files
// inside Dir, and one that's already gone is fine.
func (f File) Remove(destination string) error {
	rel, err := filepath.Rel(f.Dir, destination)
	if err != nil || !filepath.IsLocal(rel) || filepath.Ext(rel) != ".html" {
		return fmt.Errorf("%s isn't an edition in %s", destination, f.Dir)
	}
	base := strings.TrimSuffix(destination, ".html")
	for _, p := range []string{base + ".html", base + ".txt"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
