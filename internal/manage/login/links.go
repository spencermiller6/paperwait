package login

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// Password links set an account's password from its email: one is sent
// when an account is made without a password, such as on the admin site or
// through the admin API, when an admin sends one again, and when someone
// asks for one on the Forgot password page. A link works once, within LinkAge, and a new one replaces the last. Setting the
// password signs out all the account's browsers; two-factor login still
// asks for its code after.

// LinkAge is how long a password link works, and LinkGap how long after
// one is sent before the account can be sent another.
const (
	LinkAge = 24 * time.Hour
	LinkGap = 5 * time.Minute
)

// A Mailer sends an email: deliver.SMTP, or a stand-in in tests.
type Mailer interface {
	Mail(ctx context.Context, to, subject, text string) error
}

// Links emails password links: through Mail, pointing at the site at URL,
// its public address, such as https://paperwait.example.com. It comes from
// the site's settings, never from a request, which anyone can fake.
type Links struct {
	Mail Mailer
	URL  string
}

// Send emails a password link to the account, welcoming it if it's new.
// It sends nothing and returns false if one was sent in the last LinkGap.
func (l *Links) Send(ctx context.Context, st *store.Store, acc store.Account, welcome bool) (bool, error) {
	token := NewToken()
	added, err := st.AddPasswordLink(ctx, acc.ID, TokenHash(token), time.Now().Add(-LinkGap))
	if err != nil || !added {
		return false, err
	}
	base := strings.TrimRight(l.URL, "/")
	link := base + "/login/password?" + url.Values{"token": {token}}.Encode()
	subject, text := "Reset your Paperwait password",
		"Someone asked to set a new password for "+acc.Email+" on "+base+". Set one here:\n\n"+link+"\n\n"+
			"The link works once, for the next 24 hours. If it wasn't you, ignore this email: your password hasn't changed.\n"
	if welcome {
		subject, text = "Set your Paperwait password",
			"An account for "+acc.Email+" has been made on "+base+". Set its password here:\n\n"+link+"\n\n"+
				"The link works once, for the next 24 hours. After that, ask for a new one with Forgot password on the login page.\n"
	}
	return true, l.Mail.Mail(ctx, acc.Email, subject, text)
}

type forgotForm struct {
	Email string
}

func (s *Server) forgotPage(w http.ResponseWriter, r *http.Request) {
	s.Render(w, r, forgotPage, site.Page{Title: "Forgot password", Bare: true,
		Data: forgotForm{Email: r.FormValue("email")}})
}

// sentNotice is what asking for a link says, whether or not there's an
// account with the email, so the page doesn't tell which emails have one.
const sentNotice = "If there's an account for that email, a link to set its password is on its way."

// forgot emails a password link to the account with the email, if there
// is one and it wasn't sent one in the last LinkGap. Sending happens after
// the reply, so how long the reply takes doesn't tell either.
func (s *Server) forgot(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.FormValue("email"))
	acc, _, err := s.Accounts().FindAccount(r.Context(), email)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.Fail(w, err)
		return
	}
	if err == nil {
		ctx := context.WithoutCancel(r.Context())
		go func() {
			if _, err := s.Links.Send(ctx, s.Accounts(), acc, false); err != nil {
				s.Log.Error("sending a password link", "account", acc.ID, "err", err)
			}
		}()
	}
	site.Redirect(w, r, "/login", sentNotice)
}

type passwordForm struct {
	Token string
}

// expiredLink is what a link that's used, too old or made up gets.
const expiredLink = "That link has been used or is more than a day old. Ask for a new one below."

// passwordPage asks for the new password a link sets.
func (s *Server) passwordPage(w http.ResponseWriter, r *http.Request) {
	token := r.FormValue("token")
	ok, err := s.Accounts().PasswordLinkValid(r.Context(), TokenHash(token), time.Now().Add(-LinkAge))
	if err != nil {
		s.Fail(w, err)
		return
	}
	if !ok {
		site.RedirectErr(w, r, "/login/forgot", expiredLink)
		return
	}
	// The token is in this page's address: don't send it to other sites.
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.renderPassword(w, r, token, "")
}

func (s *Server) renderPassword(w http.ResponseWriter, r *http.Request, token, problem string) {
	s.Render(w, r, passwordPage, site.Page{Title: "Set your password", Bare: true, Private: true, Error: problem,
		Data: passwordForm{Token: token}})
}

// setPassword sets the password a link is for, using the link up.
func (s *Server) setPassword(w http.ResponseWriter, r *http.Request) {
	token, pw := r.FormValue("token"), r.FormValue("new_password")
	if err := CheckPassword(pw); err != nil {
		s.renderPassword(w, r, token, capitalize(err.Error())+".")
		return
	}
	if pw != r.FormValue("again") {
		s.renderPassword(w, r, token, "The passwords don't match.")
		return
	}
	hash, err := Hash(pw)
	if err != nil {
		s.Fail(w, err)
		return
	}
	account, err := s.Accounts().UsePasswordLink(r.Context(), TokenHash(token), time.Now().Add(-LinkAge), hash)
	if err != nil {
		s.Fail(w, err)
		return
	}
	if account == 0 {
		site.RedirectErr(w, r, "/login/forgot", expiredLink)
		return
	}
	site.Redirect(w, r, "/login", "Your password is set. Log in with it.")
}
