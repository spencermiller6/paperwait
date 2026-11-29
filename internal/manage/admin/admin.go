// Package admin is the admin site: a web UI, apart from the one accounts
// use, for managing the accounts themselves. It's served on its own address
// by `paperwait admin serve`, and logged in to by an admin, not an account:
// by its name, its password and a code from its authenticator app, all
// three every time. A session ends a fixed time after logging in, however
// much it's used. Admins are made from the CLI only, with `paperwait admin
// add`, so nothing on the web can make one.
package admin

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"paperwait/internal/builder"
	"paperwait/internal/manage/accounts"
	"paperwait/internal/manage/login"
	"paperwait/internal/manage/twofactor"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

//go:embed templates/*
var templates embed.FS

var (
	loginPage    = site.Parse("admin-login", templates, "templates/bar.html.tmpl", "templates/login.html.tmpl")
	accountsPage = site.Parse("admin-accounts", templates, "templates/bar.html.tmpl", "templates/accounts.html.tmpl")
	accountPage  = site.Parse("admin-account", templates, "templates/bar.html.tmpl", "templates/account.html.tmpl")
)

// cookie is the admin session cookie's name, apart from the accounts' one.
const cookie = "paperwait_admin"

// SessionLength is how long an admin stays signed in after logging in.
const SessionLength = 15 * time.Minute

// failDelay slows down guessing.
const failDelay = time.Second

// noAdmin is compared against when there's no admin with the name, so a
// wrong name takes as long as a wrong password.
var noAdmin, _ = login.Hash("no admin has this password")

// A Server serves the admin site.
type Server struct {
	site.Site
	Builder *builder.Builder // deletes the feeds of accounts being deleted
}

// Handler serves the admin site over the whole store st.
func Handler(st *store.Store, b *builder.Builder, log *slog.Logger) http.Handler {
	s := &Server{Site: site.New(st, log), Builder: b}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.logIn)
	mux.HandleFunc("POST /logout", s.logOut)
	mux.HandleFunc("GET /{$}", s.accounts)
	mux.HandleFunc("POST /accounts", s.addAccount)
	mux.HandleFunc("GET /accounts/{id}", s.account)
	mux.HandleFunc("POST /accounts/{id}/password", s.setPassword)
	mux.HandleFunc("POST /accounts/{id}/two-factor/off", s.turnOffTwoFactor)
	mux.HandleFunc("POST /accounts/{id}/delete", s.deleteAccount)
	// Reject form posts made from other sites, which a browser would
	// otherwise send along with the session cookie for this one.
	return http.NewCrossOriginProtection().Handler(s.gate(mux))
}

type sessionKey struct{}

// session is who a request is signed in as, and until when.
type session struct {
	Admin store.Admin
	Ends  time.Time
}

// gate sends a browser that isn't signed in as an admin to the login page.
func (s *Server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			next.ServeHTTP(w, r)
			return
		}
		var sess session
		if c, err := r.Cookie(cookie); err == nil {
			id, ends, err := s.Accounts().AdminSession(r.Context(), tokenHash(c.Value), time.Now())
			if err != nil {
				s.Fail(w, err)
				return
			}
			if id != 0 {
				if sess.Admin, err = s.Accounts().GetAdmin(r.Context(), id); err != nil {
					s.Fail(w, err)
					return
				}
				sess.Ends = ends
			}
		}
		if sess.Admin.ID == 0 {
			if r.Method == http.MethodPost && r.URL.Path != "/logout" {
				site.RedirectErr(w, r, "/login", "Your session ended, so that wasn't done. Log in again.")
			} else {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			}
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	})
}

func sessionOf(r *http.Request) session {
	sess, _ := r.Context().Value(sessionKey{}).(session)
	return sess
}

// bar is what the bar atop each page shows.
type bar struct {
	Admin string
	Left  string // how long the session has left
}

func barOf(r *http.Request) bar {
	sess := sessionOf(r)
	if sess.Admin.ID == 0 {
		return bar{}
	}
	mins := int(time.Until(sess.Ends).Round(time.Minute) / time.Minute)
	left := "less than a minute"
	if mins == 1 {
		left = "1 minute"
	} else if mins > 1 {
		left = strconv.Itoa(mins) + " minutes"
	}
	return bar{Admin: sess.Admin.Name, Left: left}
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, t *template.Template, title, problem string, data any) {
	s.Render(w, r, t, site.Page{Title: title + " · admin", Bare: true, Error: problem, Data: struct {
		Bar  bar
		Page any
	}{barOf(r), data}})
}

// ---- logging in ----

type loginForm struct{ Name string }

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, loginPage, "Log in", "", loginForm{})
}

// logIn signs the browser in as the admin, given its name, password and a
// code, for SessionLength.
func (s *Server) logIn(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := strings.TrimSpace(r.FormValue("name"))
	a, hash, secret, last, err := s.Accounts().FindAdmin(ctx, name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.Fail(w, err)
		return
	}
	if hash == nil {
		hash = noAdmin
	}
	ok := bcrypt.CompareHashAndPassword(hash, []byte(r.FormValue("password"))) == nil && a.ID != 0
	problem := "That name, password and code don't match an admin."
	if ok {
		var step int64
		step, err = twofactor.Check(secret, r.FormValue("code"), last, time.Now())
		if err == nil {
			ok, err = s.Accounts().UseAdminTOTPStep(ctx, a.ID, step)
			if err == nil && !ok {
				err = twofactor.ErrUsed
			}
		}
		if errors.Is(err, twofactor.ErrUsed) {
			problem = "That code was used already. Wait for the next one."
		} else if err != nil && !twofactor.Wrong(err) {
			s.Fail(w, err)
			return
		}
		ok = err == nil
	}
	if !ok {
		select {
		case <-time.After(failDelay):
		case <-ctx.Done():
			return
		}
		s.render(w, r, loginPage, "Log in", problem, loginForm{Name: name})
		return
	}
	value := login.NewToken()
	ends := time.Now().Add(SessionLength)
	if err := s.Accounts().AddAdminSession(ctx, a.ID, tokenHash(value), ends); err != nil {
		s.Fail(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: value, Path: "/", MaxAge: int(SessionLength.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookie); err == nil {
		if err := s.Accounts().DeleteAdminSession(r.Context(), tokenHash(c.Value)); err != nil {
			s.Fail(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true,
		SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// tokenHash is what the store keeps of a session's token.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ---- accounts ----

type accountRow struct {
	store.Account
	Feeds int
}

func (s *Server) accounts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	list, err := s.Accounts().ListAccounts(ctx)
	if err != nil {
		s.Fail(w, err)
		return
	}
	rows := make([]accountRow, len(list))
	for i, acc := range list {
		feeds, err := s.Accounts().As(acc.ID).ListFeeds(ctx)
		if err != nil {
			s.Fail(w, err)
			return
		}
		rows[i] = accountRow{acc, len(feeds)}
	}
	s.render(w, r, accountsPage, "Accounts", "", rows)
}

func (s *Server) addAccount(w http.ResponseWriter, r *http.Request) {
	pw := r.FormValue("password")
	if pw != r.FormValue("again") {
		site.RedirectErr(w, r, "/#add", "The passwords don't match.")
		return
	}
	acc, err := accounts.Add(r.Context(), s.Accounts(), r.FormValue("email"), pw)
	if err != nil {
		site.RedirectErr(w, r, "/#add", capitalize(err.Error())+".")
		return
	}
	site.Redirect(w, r, "/", "Added "+acc.Email+".")
}

// accountFromPath loads the account named by the {id} path segment,
// writing a 404 and returning false if there's none.
func (s *Server) accountFromPath(w http.ResponseWriter, r *http.Request) (store.Account, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Account{}, false
	}
	acc, err := s.Accounts().GetAccount(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return acc, false
	} else if err != nil {
		s.Fail(w, err)
		return acc, false
	}
	return acc, true
}

func path(acc store.Account) string { return "/accounts/" + strconv.FormatInt(acc.ID, 10) }

func (s *Server) account(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	feeds, err := s.Accounts().As(acc.ID).ListFeeds(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.render(w, r, accountPage, acc.Email, "", struct {
		accountRow
		Path string
	}{accountRow{acc, len(feeds)}, path(acc)})
}

func (s *Server) setPassword(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	pw := r.FormValue("password")
	if pw != r.FormValue("again") {
		site.RedirectErr(w, r, path(acc), "The passwords don't match.")
		return
	}
	if err := accounts.SetPassword(r.Context(), s.Accounts(), acc.ID, pw); err != nil {
		if login.CheckPassword(pw) != nil {
			site.RedirectErr(w, r, path(acc), capitalize(err.Error())+".")
		} else {
			s.Fail(w, err)
		}
		return
	}
	site.Redirect(w, r, path(acc), "Password set for "+acc.Email+". Its browsers are signed out.")
}

func (s *Server) turnOffTwoFactor(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	if err := accounts.TurnOffTwoFactor(r.Context(), s.Accounts(), acc.ID); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, path(acc), "Two-factor login is off for "+acc.Email+".")
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(r.FormValue("email")), acc.Email) {
		site.RedirectErr(w, r, path(acc)+"#delete", "That isn't the account's email, so nothing was deleted.")
		return
	}
	leftovers, err := accounts.Delete(r.Context(), s.Accounts(), s.Builder, acc.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	warning := ""
	if len(leftovers) > 0 {
		warning = fmt.Sprintf("Some email sources' addresses couldn't be deleted. Delete them at: %s",
			strings.Join(leftovers, ", "))
	}
	site.RedirectWarn(w, r, "/", "Deleted "+acc.Email+".", warning)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// CheckName reports what's wrong with a new admin's name, if anything.
func CheckName(name string) error {
	switch {
	case name == "":
		return errors.New("an admin needs a name")
	case len(name) > 64:
		return errors.New("an admin's name can't be longer than 64 characters")
	case strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' }):
		return errors.New("an admin's name can't have spaces in it")
	}
	return nil
}
