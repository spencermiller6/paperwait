// Package login keeps the web UI behind accounts: every page needs a
// browser signed in to one, by its email and password, and shows only that
// account's feeds and settings. Accounts are made with `paperwait user add`.
// Signing in gives the browser a session that lasts until it logs out, or
// until the account's password is changed, which signs out its other
// browsers.
package login

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

//go:embed templates/*
var templates embed.FS

var page = site.Parse("login", templates, "templates/login.html.tmpl")

// cookie is the session cookie's name.
const cookie = "paperwait_session"

// cookieAge is as long as browsers keep a cookie (Chrome's limit).
const cookieAge = 400 * 24 * time.Hour

// failDelay slows down guessing a password.
const failDelay = time.Second

// Hash hashes a password for Store.AddAccount and Store.SetPassword.
func Hash(password string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
}

// CheckEmail checks an email to log in with, returning it without any name.
func CheckEmail(raw string) (string, error) {
	email, err := deliver.Recipient(raw)
	if err == nil && email == "" {
		err = errors.New("an account needs an email address")
	}
	return email, err
}

// CheckPassword reports what's wrong with a new password, if anything.
func CheckPassword(pw string) error {
	if pw == "" {
		return errors.New("the password can't be empty")
	}
	// bcrypt only looks at the first 72 bytes.
	if len(pw) > 72 {
		return errors.New("the password can't be longer than 72 characters")
	}
	return nil
}

// noAccount is compared against when there's no account with the email, so
// a wrong email takes as long as a wrong password.
var noAccount, _ = Hash("no account has this password")

// A Server serves the login and logout pages, and the forms that change an
// account's email and password, and keeps the rest behind them.
type Server struct {
	site.Site
}

// Register adds the login and logout pages, and the account forms, to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.logIn)
	mux.HandleFunc("POST /logout", s.logOut)
	mux.HandleFunc("POST /settings/account/email", s.changeEmail)
	mux.HandleFunc("POST /settings/account/password", s.changePassword)
}

// Gate sends a browser that isn't signed in to the login page, which brings
// it back to where it was going, and marks the requests of one that is with
// its account (see site.WithAccount).
func (s *Server) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, err := s.signedIn(r)
		if err != nil {
			s.Fail(w, err)
			return
		}
		if account != 0 {
			r = r.WithContext(site.WithAccount(r.Context(), account))
		} else if r.URL.Path != "/login" {
			http.Redirect(w, r, "/login?"+url.Values{"next": {r.URL.RequestURI()}}.Encode(), http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// signedIn returns the account r's browser is signed in to, or zero.
func (s *Server) signedIn(r *http.Request) (int64, error) {
	c, err := r.Cookie(cookie)
	if err != nil {
		return 0, nil
	}
	return s.Accounts().SessionAccount(r.Context(), tokenHash(c.Value))
}

type form struct {
	Next  string
	Email string
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.FormValue("next"))
	if site.AccountOf(r.Context()) != 0 {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	s.render(w, r, form{Next: next}, "")
}

func (s *Server) logIn(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.FormValue("next"))
	email := strings.TrimSpace(r.FormValue("email"))
	account, hash, err := s.Accounts().FindAccount(r.Context(), email)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.Fail(w, err)
		return
	}
	if hash == nil {
		hash = noAccount // an account without a password can't log in either
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(r.FormValue("password"))) != nil || account.ID == 0 {
		if !s.wait(r) {
			return
		}
		s.render(w, r, form{Next: next, Email: email}, "That email and password don't match an account.")
		return
	}
	if err := s.startSession(w, r, account.ID); err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// wait is failDelay, after a wrong password; false if the browser gave up.
func (s *Server) wait(r *http.Request) bool {
	select {
	case <-time.After(failDelay):
		return true
	case <-r.Context().Done():
		return false
	}
}

// startSession signs the browser in to the account.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, account int64) error {
	token := make([]byte, 32)
	rand.Read(token)
	value := base64.RawURLEncoding.EncodeToString(token)
	if err := s.Accounts().AddSession(r.Context(), account, tokenHash(value)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: value, Path: "/", MaxAge: int(cookieAge.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return nil
}

func (s *Server) logOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookie); err == nil {
		if err := s.Accounts().DeleteSession(r.Context(), tokenHash(c.Value)); err != nil {
			s.Fail(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// accountPage is where the account forms are, and come back to.
const accountPage = "/settings#account"

// checkCurrent reports whether the form's current_password is the signed-in
// account's, redirecting back with a problem and returning false if it isn't.
func (s *Server) checkCurrent(w http.ResponseWriter, r *http.Request) bool {
	hash, err := s.Accounts().PasswordHash(r.Context(), site.AccountOf(r.Context()))
	if err != nil {
		s.Fail(w, err)
		return false
	}
	if hash == nil || bcrypt.CompareHashAndPassword(hash, []byte(r.FormValue("current_password"))) != nil {
		if s.wait(r) {
			site.RedirectErr(w, r, accountPage, "That isn't your current password.")
		}
		return false
	}
	return true
}

// changeEmail changes the email the account logs in with. Nobody is signed out.
func (s *Server) changeEmail(w http.ResponseWriter, r *http.Request) {
	email, err := CheckEmail(r.FormValue("email"))
	if err != nil {
		site.RedirectErr(w, r, accountPage, capitalize(err.Error())+".")
		return
	}
	if !s.checkCurrent(w, r) {
		return
	}
	err = s.Accounts().SetEmail(r.Context(), site.AccountOf(r.Context()), email)
	if errors.Is(err, store.ErrExists) {
		site.RedirectErr(w, r, accountPage, "Another account already uses "+email+".")
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, accountPage, "You now log in as "+email+".")
}

// changePassword changes the account's password, signing out its other
// browsers but not this one.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	pw := r.FormValue("new_password")
	if err := CheckPassword(pw); err != nil {
		site.RedirectErr(w, r, accountPage, capitalize(err.Error())+".")
		return
	}
	if pw != r.FormValue("again") {
		site.RedirectErr(w, r, accountPage, "The new passwords don't match.")
		return
	}
	if !s.checkCurrent(w, r) {
		return
	}
	hash, err := Hash(pw)
	if err != nil {
		s.Fail(w, err)
		return
	}
	var keep string
	if c, err := r.Cookie(cookie); err == nil {
		keep = tokenHash(c.Value)
	}
	if err := s.Accounts().SetPassword(r.Context(), site.AccountOf(r.Context()), hash, keep); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, accountPage, "Password changed. Your other browsers are signed out.")
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, f form, problem string) {
	s.Render(w, r, page, site.Page{Title: "Log in", Bare: true, Error: problem, Data: f})
}

// tokenHash is what the store keeps of a session's token, so a copy of the
// database can't be used to sign in.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// safeNext is where to go after signing in: next, if it's a page on this
// site, or else the front page.
func safeNext(next string) string {
	u, err := url.Parse(next)
	if err != nil || next == "" || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(next, "/") ||
		strings.HasPrefix(next, "//") || strings.HasPrefix(next, `/\`) || strings.HasPrefix(next, "/login") {
		return "/"
	}
	return next
}
