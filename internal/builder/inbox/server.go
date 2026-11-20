package inbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/emersion/go-smtp"

	"myfeed/internal/store"
)

// MaxMessage bounds the size of a message myfeed accepts.
const MaxMessage = 10 << 20

// A Server receives mail for email sources over SMTP, as the mail server
// for Domain: each message sent to a source's address becomes a story in
// it. Mail for an address no source has is refused.
type Server struct {
	Store  *store.Store
	Log    *slog.Logger
	Domain string // the domain addresses are at, such as myfeed.example.com
	Addr   string // where to listen, such as ":25"
}

// Serve receives mail until ctx is done.
func (s *Server) Serve(ctx context.Context) error {
	srv := smtp.NewServer(smtp.BackendFunc(func(*smtp.Conn) (smtp.Session, error) {
		return &session{s: s, ctx: ctx}, nil
	}))
	srv.Addr = s.Addr
	srv.Domain = s.Domain
	srv.MaxMessageBytes = MaxMessage
	srv.MaxRecipients = 20
	srv.ReadTimeout = time.Minute
	srv.WriteTimeout = time.Minute

	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	s.Log.Info("receiving email", "addr", ln.Addr().String(), "domain", s.Domain)
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, smtp.ErrServerClosed) && ctx.Err() == nil {
		return err
	}
	return nil
}

// Receive stores a message's story (see Story) in url's sources, in every
// feed that has one, and returns how many new stories that made.
func (s *Server) Receive(ctx context.Context, url string, item store.NewItem) (int, error) {
	sources, err := s.Store.SourcesAt(ctx, url)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, src := range sources {
		added, err := s.Store.UpsertItems(ctx, src.ID, []store.NewItem{item})
		if err != nil {
			return n, err
		}
		n += added
		if err := s.Store.RecordFetch(ctx, src.ID, "", "", "", nil); err != nil {
			return n, err
		}
	}
	return n, nil
}

type session struct {
	s    *Server
	ctx  context.Context
	urls []string // the sources' URLs the message is for
}

var noSuchAddress = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "No such address"}

func (ss *session) Mail(string, *smtp.MailOptions) error { return nil }

func (ss *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	to = strings.ToLower(strings.TrimSpace(to))
	if !strings.HasSuffix(to, "@"+strings.ToLower(ss.s.Domain)) {
		return noSuchAddress
	}
	url := store.EmailScheme + to
	sources, err := ss.s.Store.SourcesAt(ss.ctx, url)
	if err != nil {
		ss.s.Log.Error("email lookup failed", "err", err)
		return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: "Try again later"}
	}
	if len(sources) == 0 {
		return noSuchAddress
	}
	ss.urls = append(ss.urls, url)
	return nil
}

func (ss *session) Data(r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	item, err := Story(bytes.NewReader(b), time.Now())
	if err != nil {
		return &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "Can't read that message"}
	}
	for _, url := range ss.urls {
		n, err := ss.s.Receive(ss.ctx, url, item)
		if err != nil {
			ss.s.Log.Error("email not stored", "to", Address(url), "err", err)
			return &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: "Try again later"}
		}
		ss.s.Log.Info("email received", "to", Address(url), "new", n)
	}
	return nil
}

func (ss *session) Reset()        { ss.urls = nil }
func (ss *session) Logout() error { return nil }
