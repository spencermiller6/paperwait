package inbox

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/smtp"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"myfeed/internal/store"
)

func TestStory(t *testing.T) {
	received := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		name, msg                    string
		title, summary, author, guid string
	}{{
		name: "plain",
		msg: "From: USPS <auto-reply@usps.com>\r\nSubject: USPS Delivery Notification\r\nMessage-ID: <abc@usps.com>\r\n" +
			"Date: Mon, 1 Jan 2001 00:00:00 +0000\r\n\r\nYour item was delivered\r\nat 2:14 pm.\r\n",
		title: "USPS Delivery Notification", summary: "Your item was delivered at 2:14 pm.", author: "USPS", guid: "<abc@usps.com>",
	}, {
		name: "encoded subject, quoted-printable HTML",
		msg: "From: shop@example.com\r\nSubject: =?UTF-8?B?WW91ciBvcmRlciBzaGlwcGVkIOKclA==?=\r\n" +
			"Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" +
			"<p>Tracking=3A <b>9400</b></p><style>p{}</style>\r\n",
		title: "Your order shipped ✔", summary: "Tracking: 9400", author: "shop@example.com",
	}, {
		name: "multipart prefers plain text, skips attachments",
		msg: "From: \"A B\" <a@b.c>\r\nSubject: Hi\r\nContent-Type: multipart/mixed; boundary=X\r\n\r\n" +
			"--X\r\nContent-Type: multipart/alternative; boundary=Y\r\n\r\n" +
			"--Y\r\nContent-Type: text/html\r\n\r\n<p>html</p>\r\n" +
			"--Y\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: base64\r\n\r\nY2Fm6Q==\r\n--Y--\r\n" +
			"--X\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=a.txt\r\n\r\nattached\r\n--X--\r\n",
		title: "Hi", summary: "café", author: "A B",
	}, {
		name:  "no subject",
		msg:   "From: x@y.z\r\n\r\nbody\r\n",
		title: "(no subject)", summary: "body", author: "x@y.z",
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			it, err := Story(strings.NewReader(tt.msg), received)
			if err != nil {
				t.Fatal(err)
			}
			if it.Title != tt.title || it.Summary != tt.summary || it.Author != tt.author || !it.PublishedAt.Equal(received) {
				t.Errorf("got %q / %q / %q / %v", it.Title, it.Summary, it.Author, it.PublishedAt)
			}
			if tt.guid != "" && it.GUID != tt.guid {
				t.Errorf("guid %q, want %q", it.GUID, tt.guid)
			}
			if it.GUID == "" {
				t.Error("no guid")
			}
		})
	}
}

func TestNewURL(t *testing.T) {
	a, err := NewURL("In.Example.com")
	b, _ := NewURL("in.example.com")
	if err != nil || a == b || !strings.HasPrefix(a, "mailto:") || !strings.HasSuffix(a, "@in.example.com") {
		t.Fatalf("%q %q %v", a, b, err)
	}
	if _, err := NewURL(""); err == nil {
		t.Error("made an address without a domain")
	}
}

// TestServer sends mail over SMTP: it reaches the source in every feed with
// the address, and mail to an unknown address is refused.
func TestServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	url, _ := NewURL("in.example.com")
	var feeds []int64
	for _, name := range []string{"A", "B"} {
		f, err := st.CreateFeed(ctx, name, "0 6 * * *", "UTC")
		if err != nil {
			t.Fatal(err)
		}
		feeds = append(feeds, f.ID)
	}
	if _, err := st.AddSource(ctx, feeds[0], store.SourceFields{URL: url, Title: "Newsletter"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CopySources(ctx, feeds[0], feeds[1], nil); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	srv := &Server{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Domain: "in.example.com", Addr: addr}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	var c *smtp.Client
	for range 50 {
		if c, err = smtp.Dial(addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("someone@proton.me"); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("nobody@in.example.com"); err == nil || !strings.Contains(err.Error(), "550") {
		t.Errorf("unknown address: %v", err)
	}
	if err := c.Rcpt(strings.ToUpper(Address(url))); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "From: USPS <u@usps.com>\r\nSubject: Delivered\r\nMessage-ID: <1@x>\r\n\r\nIt came.\r\n")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	c.Quit()

	for _, feed := range feeds {
		sources, err := st.ListSources(ctx, feed)
		if err != nil {
			t.Fatal(err)
		}
		if len(sources) != 1 || sources[0].LastFetchedAt.IsZero() {
			t.Fatalf("feed %d: %+v", feed, sources)
		}
		if when, ok, err := st.OldestStory(ctx, feed); err != nil || !ok || time.Since(when) > time.Minute {
			t.Errorf("feed %d: story at %v, %v, %v", feed, when, ok, err)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("serve: %v", err)
	}
}
