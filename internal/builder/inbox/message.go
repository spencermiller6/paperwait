package inbox

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"

	"golang.org/x/net/html/charset"

	"myfeed/internal/store"
	"myfeed/internal/textutil"
)

const maxSummaryLen = 1000

// maxParts bounds how many parts of a multipart message are looked at.
const maxParts = 50

var words = &mime.WordDecoder{CharsetReader: charset.NewReaderLabel}

// Story turns a message into a story: its subject is the headline, its text
// the summary and its sender the author. It's dated when it was received,
// so it lands in the edition it arrived in, whatever date it claims.
func Story(r io.Reader, received time.Time) (store.NewItem, error) {
	msg, err := mail.ReadMessage(r)
	if err != nil {
		return store.NewItem{}, fmt.Errorf("read message: %w", err)
	}
	subject, err := words.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		subject = msg.Header.Get("Subject")
	}
	subject = strings.Join(strings.Fields(subject), " ")
	if subject == "" {
		subject = "(no subject)"
	}
	body, _ := text(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body, 0)
	return store.NewItem{
		GUID:        messageID(msg, subject, body),
		Title:       subject,
		Summary:     textutil.Truncate(strings.Join(strings.Fields(body), " "), maxSummaryLen),
		Author:      sender(msg.Header.Get("From")),
		PublishedAt: received,
	}, nil
}

// sender is the name the message is from, or its address without one.
func sender(from string) string {
	p := mail.AddressParser{WordDecoder: words}
	a, err := p.Parse(from)
	if err != nil {
		return strings.TrimSpace(from)
	}
	if a.Name != "" {
		return a.Name
	}
	return a.Address
}

// messageID identifies the message, so the same one received twice is
// stored once.
func messageID(msg *mail.Message, subject, body string) string {
	if id := strings.TrimSpace(msg.Header.Get("Message-Id")); id != "" {
		return id
	}
	sum := sha1.Sum([]byte(msg.Header.Get("Date") + "\n" + msg.Header.Get("From") + "\n" + subject + "\n" + body))
	return hex.EncodeToString(sum[:])
}

// text is a part's readable text: its plain text, or its HTML as plain
// text, preferring plain text among a multipart message's parts. It's false
// if the part has neither.
func text(contentType, encoding string, body io.Reader, depth int) (string, bool) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if contentType == "" || err != nil {
		mediaType, params = "text/plain", map[string]string{}
	}
	body = decode(encoding, body)
	switch {
	case strings.HasPrefix(mediaType, "multipart/") && depth < 5:
		var plain, html string
		mr := multipart.NewReader(body, params["boundary"])
		for range maxParts {
			part, err := mr.NextRawPart()
			if err != nil {
				break
			}
			if d, _, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition")); d == "attachment" {
				continue
			}
			ct := part.Header.Get("Content-Type")
			t, ok := text(ct, part.Header.Get("Content-Transfer-Encoding"), part, depth+1)
			switch {
			case !ok:
			case strings.HasPrefix(ct, "text/html"):
				html = cmp.Or(html, t)
			default:
				plain = cmp.Or(plain, t)
			}
		}
		return cmp.Or(plain, html), plain != "" || html != ""
	case mediaType == "text/plain", mediaType == "text/html":
		b, err := io.ReadAll(io.LimitReader(body, 1<<20))
		if err != nil && len(b) == 0 {
			return "", false
		}
		if cs := params["charset"]; cs != "" {
			if r, err := charset.NewReaderLabel(cs, bytes.NewReader(b)); err == nil {
				if conv, err := io.ReadAll(r); err == nil {
					b = conv
				}
			}
		}
		if mediaType == "text/html" {
			return textutil.StripHTML(string(b)), true
		}
		return string(b), true
	}
	return "", false
}

// decode undoes a part's Content-Transfer-Encoding.
func decode(encoding string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &skipSpace{r: r})
	}
	return r
}

// skipSpace drops the line breaks a base64 body is wrapped with.
type skipSpace struct{ r io.Reader }

func (s *skipSpace) Read(p []byte) (int, error) {
	for {
		n, err := s.r.Read(p)
		j := 0
		for _, c := range p[:n] {
			if c != '\r' && c != '\n' && c != ' ' && c != '\t' {
				p[j] = c
				j++
			}
		}
		if j > 0 || err != nil {
			return j, err
		}
	}
}
