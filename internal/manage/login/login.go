// Package login keeps the web UI behind a password, once one is set with
// `myfeed passwd`. Until then the web UI is open, as it is on a laptop.
// Signing in gives the browser a session that lasts until it logs out, or
// until the password is changed, which signs out every browser.
package login

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"myfeed/internal/reader/site"
)

//go:embed templates/*
var templates embed.FS

var page = site.Parse("login", templates, "templates/login.html.tmpl")

// cookie is the session cookie's name.
const cookie = "myfeed_session"

// cookieAge is as long as browsers keep a cookie (Chrome's limit).
const cookieAge = 400 * 24 * time.Hour

// failDelay slows down guessing the password.
const failDelay = time.Second

// Hash hashes a password for Store.SetPassword.
func Hash(password string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
}

// A Server serves the login and logout pages and keeps the rest behind them.
type Server struct {
	site.Site
}

// Register adds the login and logout pages to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.logIn)
	mux.HandleFunc("POST /logout", s.logOut)
}

// Gate sends a browser that isn't signed in to the login page, which brings
// it back to where it was going. With no password set, everyone is let in.
func (s *Server) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			next.ServeHTTP(w, r)
			return
		}
		in, err := s.signedIn(r)
		if err != nil {
			s.Fail(w, err)
			return
		}
		if !in {
			http.Redirect(w, r, "/login?"+url.Values{"next": {r.URL.RequestURI()}}.Encode(), http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Required reports whether a password is set, so signing in is needed.
func (s *Server) Required(ctx context.Context) (bool, error) {
	hash, err := s.Store.PasswordHash(ctx)
	return hash != nil, err
}

// signedIn reports whether r may see the web UI: it has a session, or no
// password is set.
func (s *Server) signedIn(r *http.Request) (bool, error) {
	required, err := s.Required(r.Context())
	if err != nil || !required {
		return !required, err
	}
	c, err := r.Cookie(cookie)
	if err != nil {
		return false, nil
	}
	return s.Store.HasSession(r.Context(), tokenHash(c.Value))
}

type form struct {
	Next string
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.FormValue("next"))
	in, err := s.signedIn(r)
	if err != nil {
		s.Fail(w, err)
		return
	}
	if in {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	s.render(w, r, form{Next: next}, "")
}

func (s *Server) logIn(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.FormValue("next"))
	hash, err := s.Store.PasswordHash(r.Context())
	if err != nil {
		s.Fail(w, err)
		return
	}
	if hash == nil {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(r.FormValue("password"))) != nil {
		select {
		case <-time.After(failDelay):
		case <-r.Context().Done():
			return
		}
		s.render(w, r, form{Next: next}, "That isn't the password.")
		return
	}
	token := make([]byte, 32)
	rand.Read(token)
	value := base64.RawURLEncoding.EncodeToString(token)
	if err := s.Store.AddSession(r.Context(), tokenHash(value)); err != nil {
		s.Fail(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: value, Path: "/", MaxAge: int(cookieAge.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) logOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookie); err == nil {
		if err := s.Store.DeleteSession(r.Context(), tokenHash(c.Value)); err != nil {
			s.Fail(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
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
