package builder

import (
	"context"

	"paperwait/internal/store"
)

// openAccount opens the database at path with one account in it, and
// returns that account's part of it, with a Hide YouTube Shorts filter
// switched off.
func openAccount(ctx context.Context, path string) (*store.Store, error) {
	st, err := store.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	acc, err := st.AddAccount(ctx, "me@example.com", nil)
	if err != nil {
		st.Close()
		return nil, err
	}
	as := st.As(acc.ID)
	// Tests were written when every database started with this filter.
	if _, err := as.SaveFilter(ctx, store.Filter{Name: "Hide YouTube Shorts", Action: store.Hide, Field: store.FieldLink,
		Match: store.MatchContains, Pattern: "youtube.com/shorts/"}); err != nil {
		st.Close()
		return nil, err
	}
	return as, nil
}
