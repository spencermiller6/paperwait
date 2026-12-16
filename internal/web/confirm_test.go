package web

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"paperwait/internal/reader/deliver"
)

// mailer keeps the last email sent through it.
type mailer struct{ to, text string }

func (m *mailer) Mail(_ context.Context, to, _, text string) error {
	m.to, m.text = to, text
	return nil
}

// An address gets no editions until the code sent to it is typed in; the
// one before it, and other settings, stay as they were.
func TestConfirmEmail(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/test.db"
	s, st, _ := newServerAt(t, path)
	emailTo := func() string {
		set, err := st.GetSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return set.EmailTo
	}
	// later makes every code sent so far older.
	later := func(seconds int) {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`UPDATE email_codes SET sent_at = sent_at - ?`, seconds); err != nil {
			t.Fatal(err)
		}
	}
	save := func(address string) response {
		return post(t, s.Handler(), "/settings", url.Values{"email_to": {address}, "clock": {"12"}})
	}
	confirm := func(code string) response {
		return post(t, s.Handler(), "/settings/email/confirm", url.Values{"code": {code}})
	}

	if r := save("new@example.com"); !strings.Contains(message(r), "isn't set up") || emailTo() != "" {
		t.Errorf("without email set up: %q, emailing to %q", message(r), emailTo())
	}
	if set, _ := st.GetSettings(ctx); set.Clock != "24" {
		t.Error("an address that can't be confirmed should leave the other settings as they were")
	}

	mail := &mailer{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s.handler = Handler(st, s.Builder, &deliver.Deliverer{Store: st, Mail: mail, Log: log}, nil, log)
	sent := func() string { // the last code sent
		t.Helper()
		m := regexp.MustCompile(`\n(\d{6})\n`).FindStringSubmatch(mail.text)
		if m == nil {
			t.Fatalf("no code in %q", mail.text)
		}
		return m[1]
	}
	wrongFor := func(code string) string {
		if code == "000000" {
			return "000001"
		}
		return "000000"
	}

	if r := save("new@example.com"); !strings.Contains(message(r), "enter the code") || mail.to != "new@example.com" {
		t.Fatalf("a new address: %q, code sent to %q", message(r), mail.to)
	}
	if set, _ := st.GetSettings(ctx); set.EmailTo != "" || set.Clock != "12" {
		t.Errorf("before confirming: emailing to %q, clock %q", set.EmailTo, set.Clock)
	}
	if r := get(t, s.Handler(), "/settings"); !strings.Contains(r.body, "Code sent to new@example.com") {
		t.Error("the Settings page should ask for the code")
	}
	code := sent()
	if r := confirm(wrongFor(code)); !strings.Contains(message(r), "isn't the code") || emailTo() != "" {
		t.Errorf("a wrong code: %q, emailing to %q", message(r), emailTo())
	}
	// Another account can't use it.
	addAccount(t, st, "other@example.com", "pw2")
	other := logIn(t, s.handler, "other@example.com", "pw2")
	if r, _ := as(t, s.handler, "POST", "/settings/email/confirm", other, url.Values{"code": {code}}); !strings.Contains(r.location, "err=") {
		t.Errorf("another account's code: got to %q", r.location)
	}
	if r := confirm(" " + code[:3] + " " + code[3:]); message(r) != "Editions are now emailed to new@example.com." || emailTo() != "new@example.com" {
		t.Errorf("the right code: %q, emailing to %q", message(r), emailTo())
	}
	if r := confirm(code); !strings.Contains(r.location, "err=") {
		t.Error("a code worked twice")
	}

	// The confirmed address needs no code again; another does, but not yet.
	if r := save("new@example.com"); message(r) != "Settings applied." {
		t.Errorf("the same address: %q", message(r))
	}
	if r := save("third@example.com"); !strings.Contains(message(r), "another can be sent in 5 minutes") || mail.to != "new@example.com" {
		t.Errorf("a second code straight away: %q", message(r))
	}
	later(5 * 60)
	save("third@example.com")
	code = sent()
	if emailTo() != "new@example.com" {
		t.Errorf("until it's confirmed, editions should still go to the old address, not %q", emailTo())
	}
	for range 5 {
		confirm(wrongFor(code))
	}
	if r := confirm(code); !strings.Contains(message(r), "no longer works") || emailTo() != "new@example.com" {
		t.Errorf("the right code after 5 wrong ones: %q", message(r))
	}

	// Codes stop working after 15 minutes.
	later(5 * 60)
	save("third@example.com")
	later(15 * 60)
	if r := confirm(sent()); !strings.Contains(message(r), "no longer works") {
		t.Errorf("an old code: %q", message(r))
	}

	// A newer code replaces the last, and five a day are sent.
	save("a@example.com")
	old := sent()
	later(5 * 60)
	save("b@example.com")
	if code := sent(); old != code {
		confirm(old)
		if emailTo() != "new@example.com" {
			t.Error("a replaced code worked")
		}
	}
	later(5 * 60)
	if r := save("c@example.com"); !strings.Contains(message(r), "another can be sent in 24 hours") || mail.to != "b@example.com" {
		t.Errorf("a sixth code in a day: %q", message(r))
	}

	// No address needs no code.
	if r := save(""); message(r) != "Settings applied." || emailTo() != "" {
		t.Errorf("no address: %q, emailing to %q", message(r), emailTo())
	}
}
