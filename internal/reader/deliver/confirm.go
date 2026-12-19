package deliver

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"time"

	"paperwait/internal/store"
	"paperwait/internal/textutil"
)

// An account's editions are emailed only to an address it has shown it can
// read, so nobody can have the server email a stranger. A new address is
// sent a code, to type in on the "Settings" page. It's a code rather than a
// link so that only the account can confirm it, not a stray click by whoever
// got the email. Until then editions go where they went before.

const (
	codeAge   = 15 * time.Minute // how long a code works
	codeTries = 5                // how many times one can be typed
)

// codeLimits bound the codes an account can have sent.
var codeLimits = store.EmailCodeLimits{Gap: 5 * time.Minute, PerDay: 5}

// A Mailer sends an email: SMTP, or a stand-in in tests.
type Mailer interface {
	Mail(ctx context.Context, to, subject, text string) error
}

// A CodeError is something to tell the user: their code isn't the one sent,
// or no longer works, or another can't be sent yet.
type CodeError string

func (e CodeError) Error() string { return string(e) }

// SendCode emails address a code to confirm it with. It returns ErrNoEmail
// if sending by email isn't set up, and a CodeError if the account was sent
// too many already.
func (d *Deliverer) SendCode(ctx context.Context, st *store.Store, address string) error {
	if d == nil || d.Mail == nil {
		return ErrNoEmail
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return err
	}
	code, now := fmt.Sprintf("%06d", n), time.Now()
	next, ok, err := st.AddEmailCode(ctx, address, code, now, codeLimits)
	if err != nil {
		return err
	}
	if !ok {
		return CodeError("a code was sent already: another can be sent in " + textutil.Wait(next.Sub(now)))
	}
	if err := d.Mail.Mail(ctx, address, "Confirm your email address for Paperwait",
		"Someone asked Paperwait to email editions of their feeds to this address. If it was you, enter this code "+
			"under \"Email\" on the \"Settings\" page:\n\n"+code+"\n\n"+
			"It works for 15 minutes. If it wasn't you, ignore this email and don't give anyone the code: "+
			"no editions will be sent here.\n"); err != nil {
		return fmt.Errorf("couldn't email a code to %s: %w", address, err)
	}
	return nil
}

// Confirming returns the account's address waiting for its code, if any.
func Confirming(ctx context.Context, st *store.Store) (string, error) {
	return st.EmailToConfirm(ctx, time.Now().Add(-codeAge), codeTries)
}

// Confirm has editions emailed to the address waiting for its code, if code
// is right, returning the address. If it isn't, the error is a CodeError.
func Confirm(ctx context.Context, st *store.Store, code string) (string, error) {
	address, ok, err := st.ConfirmEmail(ctx, strings.Join(strings.Fields(code), ""), time.Now().Add(-codeAge), codeTries)
	switch {
	case err != nil:
		return "", err
	case address == "":
		return "", CodeError("that code no longer works. Enter the address again to get a new one")
	case !ok:
		return "", CodeError("that isn't the code sent to " + address)
	}
	return address, nil
}
