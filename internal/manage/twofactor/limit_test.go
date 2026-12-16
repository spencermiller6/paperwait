package twofactor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"paperwait/internal/store"
)

func TestWaitAfter(t *testing.T) {
	for wrong, want := range map[int]time.Duration{0: 0, 1: 0, 5: 0, 6: time.Minute, 7: 2 * time.Minute, 9: 8 * time.Minute,
		16: 1024 * time.Minute, 17: 24 * time.Hour, 18: 24 * time.Hour, 5000: 24 * time.Hour} {
		if got := waitAfter(wrong); got != want {
			t.Errorf("after %d wrong codes: wait %v, want %v", wrong, got, want)
		}
	}
}

// An account and an admin wait alike, longer after each wrong code, with
// codes given too early neither checked nor counted.
func TestLimited(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	acc, err := st.AddAccount(ctx, "me@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	boss, err := st.AddAdmin(ctx, "boss", []byte("x"), "x", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		codes store.Codes
		reset map[string]func() error
	}{
		"account": {st.AccountCodes(acc.ID), map[string]func() error{
			"password": func() error { return st.SetPassword(ctx, acc.ID, []byte("y"), "") },
			"secret":   func() error { return st.SetTOTPSecret(ctx, acc.ID, "y", 0, nil, "") }}},
		"admin": {st.AdminCodes(boss.ID), map[string]func() error{
			"password": func() error { return st.SetAdminPassword(ctx, boss.ID, []byte("y")) },
			"secret":   func() error { return st.SetAdminTOTPSecret(ctx, boss.ID, "y", 0, nil) }}},
	} {
		now := time.Now()
		checks := 0
		give := func(result error) error {
			return Limited(ctx, c.codes, now, func() error { checks++; return result })
		}
		for range 5 {
			if err := give(errWrong); !Wrong(err) {
				t.Fatalf("%s: an early wrong code: %v", name, err)
			}
		}
		for _, want := range []string{"1 minute.", "2 minutes.", "4 minutes."} {
			if err := give(errWrong); !Refused(err) || Wrong(err) || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, want to wait %s", name, err, want)
			}
			before := checks
			if err := give(nil); !Refused(err) || checks != before {
				t.Errorf("%s: a code given too early was checked: %v", name, err)
			}
			var wait waitError
			errors.As(give(nil), &wait)
			now = now.Add(wait.left)
		}
		if err := give(nil); err != nil {
			t.Errorf("%s: a right code after waiting: %v", name, err)
		}
		if err := give(errWrong); !Wrong(err) {
			t.Errorf("%s: a right code should start the count again: %v", name, err)
		}
		for what, reset := range c.reset {
			for range 6 {
				give(errWrong)
			}
			if err := give(nil); err == nil {
				t.Fatalf("%s: should have to wait", name)
			}
			if err := reset(); err != nil {
				t.Fatal(err)
			}
			if err := give(nil); err != nil {
				t.Errorf("%s: a new %s should end the wait: %v", name, what, err)
			}
		}
		// A failure isn't a wrong code's fault, and is passed on.
		broken := errors.New("broken")
		if err := give(broken); !errors.Is(err, broken) || Refused(err) {
			t.Errorf("%s: a failure: %v", name, err)
		}
	}
}
