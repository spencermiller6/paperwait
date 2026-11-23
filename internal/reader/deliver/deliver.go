// Package deliver sends each edition of a feed to the reader as its block
// ends, by the feed's mode. Every edition can be read on the web, which
// needs no sending; email is the first mode that sends, and others can
// join it as more Modes.
package deliver

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"paperwait/internal/reader"
	"paperwait/internal/store"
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
	Log   *slog.Logger
}

// Block sends the feed's edition for the block ending at blockEnd, by its
// mode. An edition with no stories isn't sent, and each block is sent at
// most once: a failed send is logged, not tried again.
func (d *Deliverer) Block(ctx context.Context, feed store.Feed, blockEnd time.Time) {
	if err := d.block(ctx, feed, blockEnd); err != nil {
		d.Log.Error("delivery failed", "feed", feed.Name, "block", blockEnd.Format(time.RFC1123), "err", err)
	}
}

func (d *Deliverer) block(ctx context.Context, feed store.Feed, blockEnd time.Time) error {
	// The edition is the feed's account's: its settings and filters.
	st := d.Store.As(feed.UserID)
	name, err := ModeOf(ctx, st, feed.ID)
	if err != nil || name == Web {
		return err
	}
	mode, ok := d.Modes[name]
	if !ok {
		return fmt.Errorf("%s isn't set up", name)
	}
	digest, err := reader.Build(ctx, st, feed, blockEnd)
	if err != nil || digest.Count() == 0 {
		return err
	}
	if first, err := st.MarkDelivered(ctx, feed.ID, blockEnd); err != nil || !first {
		return err
	}
	edition, err := digest.Render()
	if err != nil {
		return err
	}
	if err := mode.Send(ctx, st, edition); err != nil {
		return err
	}
	d.Log.Info("delivered", "feed", feed.Name, "mode", name, "block", blockEnd.Format(time.RFC1123), "stories", digest.Count())
	return nil
}
