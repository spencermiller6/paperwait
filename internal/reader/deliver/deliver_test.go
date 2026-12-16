package deliver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"paperwait/internal/reader"
	"paperwait/internal/store"
)

// sent records what's sent through it, and the accounts it's sent for.
type sent struct {
	editions []reader.Rendered
	accounts []int64
	err      error
}

func (s *sent) Send(_ context.Context, st *store.Store, ed reader.Rendered) error {
	s.editions = append(s.editions, ed)
	s.accounts = append(s.accounts, st.Account())
	return s.err
}

// TestBlockIsTheAccounts checks that a feed's edition is made and sent with
// its own account's settings, whichever store the Deliverer has.
func TestBlockIsTheAccounts(t *testing.T) {
	ctx := context.Background()
	mine, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer mine.Close()
	acc, _ := mine.AddAccount(ctx, "other@example.com", nil)
	other := mine.As(acc.ID)
	mode := &sent{}
	d := &Deliverer{Store: mine, Modes: map[string]Mode{Email: mode}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	end := time.Date(2026, 10, 22, 6, 0, 0, 0, time.UTC)
	feed, _ := other.CreateFeed(ctx, "Theirs", "0 6 * * *")
	other.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a/feed"})
	srcs, _ := other.ListSources(ctx, feed.ID)
	other.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "a", Title: "Story", PublishedAt: end.Add(-time.Hour)},
		{GUID: "b", Title: "Hidden", PublishedAt: end.Add(-time.Hour)}})
	other.SaveFilter(ctx, store.Filter{Name: "Hide", Action: store.Hide, Field: store.FieldTitle,
		Match: store.MatchContains, Pattern: "hidden", Enabled: true})
	SetMode(ctx, other, feed.ID, Email)

	d.Block(ctx, feed, end)
	if len(mode.editions) != 1 || mode.accounts[0] != acc.ID || strings.Contains(mode.editions[0].Text, "Hidden") {
		t.Fatalf("sent for accounts %v: %+v", mode.accounts, mode.editions)
	}
}

func TestBlock(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var logged bytes.Buffer
	mode := &sent{}
	d := &Deliverer{Store: st, Modes: map[string]Mode{Email: mode}, Log: slog.New(slog.NewTextHandler(&logged, nil))}

	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	feed, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, feed.ID)
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "a", Title: "Story", PublishedAt: day(22).Add(-time.Hour)}})

	// A feed read on the web only isn't sent.
	d.Block(ctx, feed, day(22))
	if len(mode.editions) != 0 {
		t.Fatalf("web feed sent %d", len(mode.editions))
	}
	if err := SetMode(ctx, st, feed.ID, Email); err != nil {
		t.Fatal(err)
	}
	// An empty block isn't sent.
	d.Block(ctx, feed, day(21))
	if len(mode.editions) != 0 {
		t.Fatalf("empty block sent %d", len(mode.editions))
	}
	// One with stories is, once.
	d.Block(ctx, feed, day(22))
	d.Block(ctx, feed, day(22))
	if len(mode.editions) != 1 || !strings.Contains(mode.editions[0].Text, "Story") {
		t.Fatalf("sent %+v", mode.editions)
	}
	// An older one isn't sent after a newer one.
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "b", Title: "Old", PublishedAt: day(20).Add(-time.Hour)}})
	d.Block(ctx, feed, day(20))
	if len(mode.editions) != 1 {
		t.Fatalf("older block sent: %d", len(mode.editions))
	}
	// A failed send is logged and not tried again.
	mode.err = errors.New("server said no")
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "c", Title: "New", PublishedAt: day(23).Add(-time.Hour)}})
	d.Block(ctx, feed, day(23))
	d.Block(ctx, feed, day(23))
	if len(mode.editions) != 2 || !strings.Contains(logged.String(), "server said no") {
		t.Fatalf("sent %d, logged %s", len(mode.editions), logged.String())
	}
	// A mode that isn't set up is logged, and the block can still be sent once it is.
	delete(d.Modes, Email)
	mode.err = nil
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "d", Title: "Later", PublishedAt: day(24).Add(-time.Hour)}})
	d.Block(ctx, feed, day(24))
	if !strings.Contains(logged.String(), "email isn't set up") {
		t.Errorf("logged %s", logged.String())
	}
	d.Modes[Email] = mode
	d.Block(ctx, feed, day(24))
	if len(mode.editions) != 3 {
		t.Errorf("sent %d once set up", len(mode.editions))
	}

	if got, _ := ModeOf(ctx, st, feed.ID); got != Email {
		t.Errorf("mode %q", got)
	}
	if err := SetMode(ctx, st, feed.ID, "pigeon"); err == nil {
		t.Error("set an unknown mode")
	}
}

// TestSend checks that an edition is sent when asked, even again, but only
// by a mode that's set up and with something in it.
// failing is a mode that can't send.
type failing struct{ err error }

func (f failing) Send(context.Context, *store.Store, reader.Rendered) error { return f.err }

func TestSend(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mode := &sent{}
	d := &Deliverer{Store: st, Modes: map[string]Mode{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	day := func(d int) time.Time { return time.Date(2026, 10, d, 6, 0, 0, 0, time.UTC) }
	feed, _ := st.CreateFeed(ctx, "Daily", "0 6 * * *")
	st.AddSource(ctx, feed.ID, store.SourceFields{URL: "http://a/feed", Title: "Wire"})
	srcs, _ := st.ListSources(ctx, feed.ID)
	st.UpsertItems(ctx, srcs[0].ID, []store.NewItem{{GUID: "a", Title: "Story", PublishedAt: day(22).Add(-time.Hour)}})

	// Nothing is emailed until the server is set up to send email.
	SetMode(ctx, st, feed.ID, Email)
	if d.Emails() {
		t.Error("emails without an email mode")
	}
	if err := d.Email(ctx, feed, day(22)); !errors.Is(err, ErrNoEmail) {
		t.Errorf("emailed without an email mode: %v", err)
	}
	d.Modes[Email] = mode
	if !d.Emails() {
		t.Fatal("doesn't email with an email mode")
	}
	// It's sent again after the scheduled send.
	d.Block(ctx, feed, day(22))
	if err := d.Email(ctx, feed, day(22)); err != nil {
		t.Fatal(err)
	}
	if len(mode.editions) != 2 || !strings.Contains(mode.editions[1].Text, "Story") {
		t.Fatalf("sent %+v", mode.editions)
	}
	// But not twice in a row.
	if err, soon := d.Email(ctx, feed, day(22)), (TooSoon{}); !errors.As(err, &soon) || len(mode.editions) != 2 {
		t.Errorf("sent again straight away: %v, sent %d", err, len(mode.editions))
	}
	d.emailed[feed.ID] = time.Now().Add(-emailGap)
	// A feed read on the web only can be emailed too.
	SetMode(ctx, st, feed.ID, Web)
	if err := d.Email(ctx, feed, day(22)); err != nil || len(mode.editions) != 3 {
		t.Errorf("web-only feed: %v, sent %d", err, len(mode.editions))
	}
	if err := d.Email(ctx, feed, day(21)); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty block: %v", err)
	}
	// One that couldn't be sent can be tried again straight away.
	d.emailed = nil
	broken := errors.New("broken")
	d.Modes[Email] = failing{broken}
	for range 2 {
		if err := d.Email(ctx, feed, day(22)); !errors.Is(err, broken) {
			t.Errorf("a failed send: %v", err)
		}
	}
	if (*Deliverer)(nil).Emails() {
		t.Error("no deliverer emails")
	}
}

func TestMessage(t *testing.T) {
	ed := reader.Rendered{Subject: "Morning — Sunday", HTML: "<p>" + strings.Repeat("long ", 300) + "</p>", Text: "Morning\n= plain"}
	raw, err := message("me@example.com", "you@example.org", ed.Subject, ed.Text, ed.HTML, time.Date(2026, 10, 25, 6, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line of %d characters", len(line))
		}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); subject != ed.Subject {
		t.Errorf("subject %q", subject)
	}
	if msg.Header.Get("To") != "you@example.org" || !strings.HasSuffix(msg.Header.Get("Message-ID"), "@example.com>") {
		t.Errorf("header %v", msg.Header)
	}
	kind, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if kind != "multipart/alternative" {
		t.Fatalf("content type %q", kind)
	}
	r := multipart.NewReader(msg.Body, params["boundary"])
	for _, want := range []struct{ kind, body string }{{"text/plain", ed.Text}, {"text/html", ed.HTML}} {
		part, err := r.NextPart() // decodes quoted-printable
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(part)
		// Lines end in CRLF in mail.
		if !strings.HasPrefix(part.Header.Get("Content-Type"), want.kind) || strings.ReplaceAll(string(body), "\r\n", "\n") != want.body {
			t.Errorf("%s part: %q", want.kind, body)
		}
	}
}

func TestRecipient(t *testing.T) {
	for raw, want := range map[string]string{"": "", " you@example.org ": "you@example.org", "You <you@example.org>": "you@example.org"} {
		if got, err := Recipient(raw); err != nil || got != want {
			t.Errorf("%q: %q, %v", raw, got, err)
		}
	}
	if _, err := Recipient("not an address"); err == nil {
		t.Error("took a non-address")
	}
}

// TestEmailSend sends an edition to a fake mail server that offers no TLS,
// so no login.
func TestEmailSend(t *testing.T) {
	ctx := context.Background()
	st, err := openAccount(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		c := textproto.NewConn(conn)
		var lines []string
		c.PrintfLine("220 fake")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			lines = append(lines, line)
			switch {
			case strings.HasPrefix(line, "EHLO"):
				c.PrintfLine("250 fake")
			case line == "DATA":
				c.PrintfLine("354 go on")
				body, _ := c.ReadDotLines()
				lines = append(lines, body...)
				c.PrintfLine("250 queued")
			case line == "QUIT":
				c.PrintfLine("221 bye")
				got <- lines
				return
			default:
				c.PrintfLine("250 ok")
			}
		}
	}()

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	e := &EmailMode{SMTP: SMTP{Host: host, Port: port, From: "me@example.com"}}
	ed := reader.Rendered{Subject: "Morning", HTML: "<p>hi</p>", Text: "hi"}
	if err := e.Send(ctx, st, ed); err == nil {
		t.Error("sent with no address to send to")
	}
	st.SaveSettings(ctx, store.Settings{EmailTo: "you@example.org"})
	if err := e.Send(ctx, st, ed); err != nil {
		t.Fatal(err)
	}
	lines := strings.Join(<-got, "\n")
	for _, want := range []string{"MAIL FROM:<me@example.com>", "RCPT TO:<you@example.org>", "Subject: Morning", "<p>hi</p>"} {
		if !strings.Contains(lines, want) {
			t.Errorf("no %q in\n%s", want, lines)
		}
	}
}
