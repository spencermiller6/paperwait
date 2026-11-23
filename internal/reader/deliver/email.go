package deliver

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"paperwait/internal/reader"
	"paperwait/internal/store"
)

// SMTP is the mail server editions are sent through.
type SMTP struct {
	Host     string
	Port     string // 587 unless set
	Username string // no login if empty
	Password string
	From     string // the sender's address; Username unless set
}

// EmailMode emails editions through SMTP to the address in the settings of
// the account whose feed it is.
type EmailMode struct {
	SMTP SMTP
}

// smtpTimeout bounds sending one edition.
const smtpTimeout = time.Minute

// Recipient checks an address to email editions to, returning it without
// any name; empty stays empty.
func Recipient(raw string) (string, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return "", nil
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil {
		return "", fmt.Errorf("%q isn't an email address", raw)
	}
	return addr.Address, nil
}

func (e *EmailMode) Send(ctx context.Context, st *store.Store, edition reader.Rendered) error {
	set, err := st.GetSettings(ctx)
	if err != nil {
		return err
	}
	if set.EmailTo == "" {
		return errors.New("there's no address to email editions to")
	}
	from := cmp.Or(e.SMTP.From, e.SMTP.Username)
	msg, err := message(from, set.EmailTo, edition, time.Now())
	if err != nil {
		return err
	}
	return e.send(ctx, from, set.EmailTo, msg)
}

// send hands msg to the server, upgrading to TLS first when it offers it,
// which logging in requires.
func (e *EmailMode) send(ctx context.Context, from, to string, msg []byte) error {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(e.SMTP.Host, cmp.Or(e.SMTP.Port, "587")))
	if err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, e.SMTP.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: e.SMTP.Host}); err != nil {
			return err
		}
	}
	if e.SMTP.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", e.SMTP.Username, e.SMTP.Password, e.SMTP.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// message is the edition as an email, its HTML with the plain text as an
// alternative.
func message(from, to string, edition reader.Rendered, now time.Time) ([]byte, error) {
	var out bytes.Buffer
	body := multipart.NewWriter(&out)
	domain := from[strings.LastIndex(from, "@")+1:]
	header := []string{
		"From: " + from,
		"To: " + to,
		"Subject: " + mime.QEncoding.Encode("utf-8", edition.Subject),
		"Date: " + now.Format(time.RFC1123Z),
		fmt.Sprintf("Message-ID: <%d.%s@%s>", now.UnixNano(), rand.Text(), domain),
		"MIME-Version: 1.0",
		"Content-Type: multipart/alternative; boundary=" + body.Boundary(),
	}
	out.WriteString(strings.Join(header, "\r\n") + "\r\n\r\n")
	// Plain text first: mail programs show the last part they can.
	for _, part := range []struct{ kind, content string }{
		{"text/plain", edition.Text},
		{"text/html", edition.HTML},
	} {
		w, err := body.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.kind + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(w)
		if _, err := qp.Write([]byte(part.content)); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}
	if err := body.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
