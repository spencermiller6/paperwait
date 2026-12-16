// Package deliver sends each edition of a feed to the reader as its block
// ends, by the feed's mode. Every edition can be read on the web, which
// needs no sending; email is the first mode that sends, and others can
// join it as more Modes.
package deliver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"paperwait/internal/reader"
	"paperwait/internal/store"
	"paperwait/internal/textutil"
)

// The modes a feed can be delivered by.
const (
	Web   = "web" // read on the web only
	Email = "email"
)

// A Choice is a mode, with what the settings page calls it.
type Choice struct {
	Mode  string
	Label string
}

// Choices are every mode, in the order they're offered.
var Choices = []Choice{{Web, "Web only"}, {Email, "Email"}}

// A Mode sends editions somewhere. st is the part of the store belonging
// to the account whose feed the edition is of, for its settings.
type Mode interface {
	Send(ctx context.Context, st *store.Store, edition reader.Rendered) error
}

// Valid reports whether mode is one of Choices.
func Valid(mode string) bool {
	return slices.ContainsFunc(Choices, func(c Choice) bool { return c.Mode == mode })
}

// ModeOf returns how the feed is delivered.
func ModeOf(ctx context.Context, st *store.Store, feedID int64) (string, error) {
	mode, err := st.DeliveryMode(ctx, feedID)
	if mode == "" {
		mode = Web
	}
	return mode, err
}

// SetMode sets how the feed is delivered, one of Choices.
func SetMode(ctx context.Context, st *store.Store, feedID int64, mode string) error {
	if !Valid(mode) {
		return fmt.Errorf("there's no delivery mode %q", mode)
	}
	if mode == Web {
		mode = ""
	}
	return st.SetDeliveryMode(ctx, feedID, mode)
}

// A Deliverer sends feeds' editions by their modes.
type Deliverer struct {
	Store *store.Store
	Modes map[string]Mode // the modes set up to send, by name
	Mail  Mailer          // sends codes confirming addresses; nil if email isn't set up
	Log   *slog.Logger

	mu      sync.Mutex
	emailed map[int64]time.Time // when Email last sent each feed's, by its ID
}

// emailGap is how long after Email sends a feed's edition it can send
// another of the feed's.
const emailGap = 5 * time.Minute

// claim reserves emailing the feed's edition now, returning how long is left
// to wait if one was sent in the last emailGap.
func (d *Deliverer) claim(feedID int64, now time.Time) (wait time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, at := range d.emailed {
		if now.Sub(at) >= emailGap {
			delete(d.emailed, id)
		}
	}
	if at, ok := d.emailed[feedID]; ok {
		return emailGap - now.Sub(at)
	}
	if d.emailed == nil {
		d.emailed = map[int64]time.Time{}
	}
	d.emailed[feedID] = now
	return 0
}

// A TooSoon is Email's error for a feed whose edition was just sent.
type TooSoon struct{ Wait time.Duration }

func (e TooSoon) Error() string { return "it was just sent: try again in " + textutil.Wait(e.Wait) }

// Block sends the feed's edition for the block ending at blockEnd, by its
// mode. An edition with no stories isn't sent, and each block is sent at
// most once: a failed send is logged, not tried again.
func (d *Deliverer) Block(ctx context.Context, feed store.Feed, blockEnd time.Time) {
	if err := d.block(ctx, feed, blockEnd); err != nil {
		d.Log.Error("delivery failed", "feed", feed.Name, "block", blockEnd.Format(time.RFC1123), "err", err)
	}
}

func (d *Deliverer) block(ctx context.Context, feed store.Feed, blockEnd time.Time) error {
	digest, mode, name, err := d.prepare(ctx, feed, blockEnd)
	if err != nil || mode == nil || digest.Count() == 0 {
		return err
	}
	st := d.Store.As(feed.UserID)
	if first, err := st.MarkDelivered(ctx, feed.ID, blockEnd); err != nil || !first {
		return err
	}
	return d.send(ctx, feed, blockEnd, digest, mode, name)
}

// ErrNoEmail is Email's error when sending by email isn't set up.
var ErrNoEmail = errors.New("sending email isn't set up")

// ErrEmpty is Email's error for an edition with no stories.
var ErrEmpty = errors.New("there's nothing in this edition to send")

// Emails reports whether editions can be sent by email: whether the server
// is set up to send it.
func (d *Deliverer) Emails() bool {
	if d == nil {
		return false
	}
	_, ok := d.Modes[Email]
	return ok
}

// Email emails the feed's edition for the block ending at blockEnd now,
// whether the feed is delivered by email or not, and whether or not it was
// sent already, but at most once every emailGap.
func (d *Deliverer) Email(ctx context.Context, feed store.Feed, blockEnd time.Time) error {
	if !d.Emails() {
		return ErrNoEmail
	}
	digest, err := reader.Build(ctx, d.Store.As(feed.UserID), feed, blockEnd)
	if err != nil {
		return err
	}
	if digest.Count() == 0 {
		return ErrEmpty
	}
	if wait := d.claim(feed.ID, time.Now()); wait > 0 {
		return TooSoon{wait}
	}
	if err := d.send(ctx, feed, blockEnd, digest, d.Modes[Email], Email); err != nil {
		d.mu.Lock()
		delete(d.emailed, feed.ID)
		d.mu.Unlock()
		return err
	}
	return nil
}

// prepare builds the feed's edition for the block ending at blockEnd, with
// the mode it's sent by and its name; no mode if it's only read on the web.
func (d *Deliverer) prepare(ctx context.Context, feed store.Feed, blockEnd time.Time) (*reader.Digest, Mode, string, error) {
	// The edition is the feed's account's: its settings and filters.
	st := d.Store.As(feed.UserID)
	name, err := ModeOf(ctx, st, feed.ID)
	if err != nil || name == Web {
		return nil, nil, name, err
	}
	mode, ok := d.Modes[name]
	if !ok {
		return nil, nil, name, fmt.Errorf("%s isn't set up", name)
	}
	digest, err := reader.Build(ctx, st, feed, blockEnd)
	return digest, mode, name, err
}

func (d *Deliverer) send(ctx context.Context, feed store.Feed, blockEnd time.Time, digest *reader.Digest, mode Mode, name string) error {
	edition, err := digest.Render()
	if err != nil {
		return err
	}
	if err := mode.Send(ctx, d.Store.As(feed.UserID), edition); err != nil {
		return err
	}
	d.Log.Info("delivered", "feed", feed.Name, "mode", name, "block", blockEnd.Format(time.RFC1123), "stories", digest.Count())
	return nil
}
