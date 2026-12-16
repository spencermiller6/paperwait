package twofactor

import (
	"context"
	"errors"
	"time"

	"paperwait/internal/textutil"
)

// Only someone with the password is asked for a code, so many wrong ones
// mean the password may be known. After freeCodes in a row, each one makes
// the account or admin wait for the next, whatever browser it comes from:
// a minute, then twice as long each time, up to maxWait. It's a wait rather
// than a lock, so a phone whose clock is off doesn't lock anyone out.
const (
	freeCodes = 5
	maxWait   = 24 * time.Hour
)

// waitAfter is how long to wait after so many wrong codes in a row.
func waitAfter(wrong int) time.Duration {
	if wrong <= freeCodes {
		return 0
	}
	d := time.Minute
	for range wrong - freeCodes - 1 {
		if d *= 2; d >= maxWait {
			return maxWait
		}
	}
	return d
}

// A Counter keeps the wrong codes given in a row; see store.Codes.
type Counter interface {
	Try(ctx context.Context, now time.Time, wait func(wrong int) time.Duration) (next time.Time, ok bool, err error)
	Clear(ctx context.Context) error
}

// waitError is the error for a code given too early, or that was wrong and
// makes the next one wait.
type waitError struct{ left time.Duration }

func (e waitError) Error() string {
	return "too many wrong codes: try again in " + textutil.Wait(e.left) +
		". If they weren't yours, change your password, which also ends the wait"
}

// Limited runs check, which is Check or Verify for one code, unless too many
// wrong ones were given before it. Its error is check's, or one for which
// Refused is true saying how long to wait.
func Limited(ctx context.Context, c Counter, now time.Time, check func() error) error {
	next, ok, err := c.Try(ctx, now, waitAfter)
	if err != nil {
		return err
	}
	if !ok {
		return waitError{next.Sub(now)}
	}
	err = check()
	if err == nil {
		return c.Clear(ctx)
	}
	if Refused(err) && next.After(now) {
		return waitError{next.Sub(now)}
	}
	return err
}

// Refused reports whether err is about the code given, such as a wrong one,
// to be shown to whoever gave it, rather than a failure.
func Refused(err error) bool {
	var wait waitError
	return Wrong(err) || errors.Is(err, ErrUsed) || errors.As(err, &wait)
}
