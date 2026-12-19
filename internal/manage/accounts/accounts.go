// Package accounts is what admins do to accounts, from the CLI, the admin
// site or the admin API: adding them, setting their passwords or emailing
// links to set them, turning off
// their two-factor login, suspending them and deleting them.
package accounts

import (
	"context"
	"errors"
	"fmt"

	"paperwait/internal/builder"
	"paperwait/internal/manage/login"
	"paperwait/internal/store"
)

// Add adds an account with the email and password, both checked first.
func Add(ctx context.Context, st *store.Store, email, password string) (store.Account, error) {
	if err := login.CheckPassword(password); err != nil {
		return store.Account{}, err
	}
	hash, err := login.Hash(password)
	if err != nil {
		return store.Account{}, err
	}
	return add(ctx, st, email, hash)
}

// Invite adds an account with the email, checked first, and no password,
// and emails it a link to set one. If the email can't be sent, the account
// is deleted again, so inviting it again starts afresh.
func Invite(ctx context.Context, st *store.Store, links *login.Links, email string) (store.Account, error) {
	acc, err := add(ctx, st, email, nil)
	if err != nil {
		return acc, err
	}
	if _, err := links.Send(ctx, st, acc, true); err != nil {
		if derr := st.DeleteAccount(ctx, acc.ID); derr != nil {
			return store.Account{}, errors.Join(err, derr)
		}
		return store.Account{}, fmt.Errorf("emailing %s a link to set its password: %w", acc.Email, err)
	}
	return acc, nil
}

// SendLink emails the account a link to set its password: its welcome again
// if it has none yet, and otherwise the one "Forgot password" sends. The last
// link stops working. If one was sent in the last login.LinkGap, it sends
// nothing and returns false.
func SendLink(ctx context.Context, st *store.Store, links *login.Links, acc store.Account) (bool, error) {
	sent, err := links.Send(ctx, st, acc, !acc.HasPassword)
	if err != nil {
		return false, fmt.Errorf("emailing %s a link to set its password: %w", acc.Email, err)
	}
	return sent, nil
}

// add adds an account with the email, checked first, and the password's hash.
func add(ctx context.Context, st *store.Store, email string, hash []byte) (store.Account, error) {
	email, err := login.CheckEmail(email)
	if err != nil {
		return store.Account{}, err
	}
	acc, err := st.AddAccount(ctx, email, hash)
	if errors.Is(err, store.ErrExists) {
		return acc, fmt.Errorf("there's already an account %q: %w", email, store.ErrExists)
	}
	return acc, err
}

// SetPassword sets the account's password, checked first, signing out its browsers.
func SetPassword(ctx context.Context, st *store.Store, id int64, password string) error {
	if err := login.CheckPassword(password); err != nil {
		return err
	}
	hash, err := login.Hash(password)
	if err != nil {
		return err
	}
	return st.SetPassword(ctx, id, hash, "")
}

// TurnOffTwoFactor turns off the account's two-factor login, for when
// its owner can't get codes any more.
func TurnOffTwoFactor(ctx context.Context, st *store.Store, id int64) error {
	return st.SetTOTPSecret(ctx, id, "", 0, nil, "")
}

// Suspend suspends the account: its feeds aren't fetched and its editions
// aren't sent, and logging in to it shows only that it's suspended, with
// its backups. Its browsers stay signed in, and nothing it has is deleted.
func Suspend(ctx context.Context, st *store.Store, id int64) error {
	return st.SetSuspended(ctx, id, true)
}

// Resume undoes Suspend. Its feeds pick up at their next block.
func Resume(ctx context.Context, st *store.Store, id int64) error {
	return st.SetSuspended(ctx, id, false)
}

// Delete deletes the account with everything it has. Its feeds are deleted
// through the builder, which deletes their email sources' addresses too;
// it returns the pages where any it couldn't delete can be deleted by hand.
func Delete(ctx context.Context, st *store.Store, b *builder.Builder, id int64) (leftovers []string, err error) {
	feeds, err := st.As(id).ListFeeds(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range feeds {
		left, err := b.DeleteFeed(ctx, f.ID)
		leftovers = append(leftovers, left...)
		if err != nil {
			return leftovers, err
		}
	}
	return leftovers, st.DeleteAccount(ctx, id)
}
