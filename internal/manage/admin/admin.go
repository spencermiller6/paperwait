// Package admin is the admin site: a web UI, apart from the one accounts
// use, for managing the accounts themselves. It's served on its own address
// by `paperwait admin serve`, and logged in to by an admin, not an account:
// by its name, its password and a code from its authenticator app (or one
// of its backup codes), all three every time. A session ends a fixed time after logging in, however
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
	mePage       = site.Parse("admin-me", templates, "templates/bar.html.tmpl", "templates/me.html.tmpl")
	codesPage    = site.Parse("admin-codes", templates, "templates/bar.html.tmpl", "templates/codes.html.tmpl")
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
	Links   *login.Links     // emails new accounts a link to set their password; nil if email isn't set up
}

// Handler serves the admin site over the whole store st. New accounts are
// emailed a link to set their password through links; with none, the admin
// sets it when adding them.
func Handler(st *store.Store, b *builder.Builder, links *login.Links, log *slog.Logger) http.Handler {
	s := &Server{Site: site.New(st, log), Builder: b, Links: links}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.logIn)
	mux.HandleFunc("POST /logout", s.logOut)
	mux.HandleFunc("GET /{$}", s.accounts)
	mux.HandleFunc("POST /accounts", s.addAccount)
	mux.HandleFunc("GET /accounts/{id}", s.account)
	mux.HandleFunc("POST /accounts/{id}/password", s.setPassword)
	if links != nil {
		mux.HandleFunc("POST /accounts/{id}/password/link", s.sendLink)
	}
	mux.HandleFunc("POST /accounts/{id}/two-factor/off", s.turnOffTwoFactor)
	mux.HandleFunc("POST /accounts/{id}/suspend", s.suspend)
	mux.HandleFunc("POST /accounts/{id}/resume", s.resume)
	mux.HandleFunc("POST /accounts/{id}/delete", s.deleteAccount)
	mux.HandleFunc("GET /me", s.me)
	mux.HandleFunc("POST /me/backup-codes", s.newBackupCodes)
	// Reject form posts made from other sites, which a browser would
	// otherwise send along with the session cookie for this one.
	public := http.NewServeMux()
	public.Handle("GET /static/", site.Static())
	public.Handle("/", s.gate(mux))
	return http.NewCrossOriginProtection().Handler(public)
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

// bar is what each page shows of the session: who's signed in, and for how
// much longer.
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

// siteName is what the admin site calls itself.
const siteName = site.Name + " admin"

// menu is the admin site's links, in the sidebar. The site has no settings
// of its own: it's drawn in the shared frame with the default look.
var menu = []site.Link{{URL: "/", Label: "Accounts"}, {URL: "/me", Label: "Your login"}}

// render draws t with nav, a Label in menu, as the current page; with none,
// it's the login page, without the menu.
func (s *Server) render(w http.ResponseWriter, r *http.Request, t *template.Template, title, nav, problem string, data any) {
	s.Render(w, r, t, site.Page{Title: title, Nav: nav, Menu: menu, Bare: nav == "",
		SiteName: siteName, Error: problem, Data: struct {
			Bar  bar
			Page any
		}{barOf(r), data}})
}

// audit logs what an admin did, for the server's journal.
func (s *Server) audit(r *http.Request, action string, attrs ...any) {
	s.Log.Info("admin action", append([]any{"admin", sessionOf(r).Admin.Name, "ip", site.ClientIP(r), "action", action},
		attrs...)...)
}

// ---- logging in ----

type loginForm struct{ Name string }

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, loginPage, "Log in", "", "", loginForm{})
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
	var backup bool
	if ok {
		now := time.Now()
		err = twofactor.Limited(ctx, s.Accounts().AdminCodes(a.ID), now, func() (err error) {
			backup, err = twofactor.Verify(secret, r.FormValue("code"), last, now,
				func(step int64) (bool, error) { return s.Accounts().UseAdminTOTPStep(ctx, a.ID, step) },
				func(hash string) (bool, error) { return s.Accounts().UseAdminBackupCode(ctx, a.ID, hash) })
			return err
		})
		if err != nil && !twofactor.Refused(err) {
			s.Fail(w, err)
			return
		}
		if err != nil && !twofactor.Wrong(err) {
			problem = capitalize(err.Error()) + "."
		}
		ok = err == nil
	}
	if !ok {
		login.Failed(s.Log, r, "admin")
		select {
		case <-time.After(failDelay):
		case <-ctx.Done():
			return
		}
		s.render(w, r, loginPage, "Log in", "", problem, loginForm{Name: name})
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
	s.Log.Info("admin action", "admin", a.Name, "ip", site.ClientIP(r), "action", "log in", "backup_code", backup)
	if !backup {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	left, err := s.Accounts().AdminBackupCodesLeft(ctx, a.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, "/", fmt.Sprintf("You used a backup code; %d left. Make new ones under Your login.", left))
}

func (s *Server) logOut(w http.ResponseWriter, r *http.Request) {
	s.audit(r, "log out")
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

type accountsView struct {
	Rows    []accountRow
	Invites bool // email is set up, so adding an account emails it a link, instead of asking for its password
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
	s.render(w, r, accountsPage, "Accounts", "Accounts", "", accountsView{rows, s.Links != nil})
}

func (s *Server) addAccount(w http.ResponseWriter, r *http.Request) {
	if s.Links != nil {
		acc, err := accounts.Invite(r.Context(), s.Accounts(), s.Links, r.FormValue("email"))
		if err != nil {
			site.RedirectErr(w, r, "/#add", capitalize(err.Error())+".")
			return
		}
		s.audit(r, "invite account", "account", acc.Email)
		site.Redirect(w, r, "/", "Added "+acc.Email+" and emailed it a link to set its password.")
		return
	}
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
	s.audit(r, "add account", "account", acc.Email)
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
	s.render(w, r, accountPage, acc.Email, "Accounts", "", struct {
		accountRow
		Path  string
		Links bool // email is set up, so it can be sent a password link
	}{accountRow{acc, len(feeds)}, path(acc), s.Links != nil})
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
	s.audit(r, "set password", "account", acc.Email)
	site.Redirect(w, r, path(acc), "Password set for "+acc.Email+". Its browsers are signed out.")
}

// sendLink emails the account a link to set its password.
func (s *Server) sendLink(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	wait := fmt.Sprintf("%d minutes", int(login.LinkGap/time.Minute))
	sent, err := accounts.SendLink(r.Context(), s.Accounts(), s.Links, acc)
	if err != nil {
		site.RedirectErr(w, r, path(acc), capitalize(err.Error())+". You can try again in "+wait+".")
		return
	}
	if !sent {
		site.RedirectErr(w, r, path(acc), acc.Email+" was sent a link less than "+wait+" ago. Wait a little, then try again.")
		return
	}
	s.audit(r, "send password link", "account", acc.Email)
	site.Redirect(w, r, path(acc), "Emailed "+acc.Email+" a link to set its password.")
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
	s.audit(r, "turn off two-factor login", "account", acc.Email)
	site.Redirect(w, r, path(acc), "Two-factor login is off for "+acc.Email+".")
}

func (s *Server) suspend(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	if err := accounts.Suspend(r.Context(), s.Accounts(), acc.ID); err != nil {
		s.Fail(w, err)
		return
	}
	s.audit(r, "suspend account", "account", acc.Email)
	site.Redirect(w, r, path(acc)+"#suspend", "Suspended "+acc.Email+".")
}

func (s *Server) resume(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	if err := accounts.Resume(r.Context(), s.Accounts(), acc.ID); err != nil {
		s.Fail(w, err)
		return
	}
	s.audit(r, "resume account", "account", acc.Email)
	site.Redirect(w, r, path(acc)+"#suspend", "Resumed "+acc.Email+".")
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
	s.audit(r, "delete account", "account", acc.Email)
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

// ---- the admin's own login ----

// me shows the signed-in admin's own login: its backup codes left, and a
// form making new ones.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	left, err := s.Accounts().AdminBackupCodesLeft(r.Context(), sessionOf(r).Admin.ID)
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.render(w, r, mePage, "Your login", "Your login", "", struct {
		Name string
		Left int
	}{sessionOf(r).Admin.Name, left})
}

// newBackupCodes replaces the signed-in admin's backup codes and shows the
// new ones, given its password and a code from its app, so a browser left
// signed in can't make codes that get past two-factor login.
func (s *Server) newBackupCodes(w http.ResponseWriter, r *http.Request) {
	ctx, a := r.Context(), sessionOf(r).Admin
	_, hash, secret, last, err := s.Accounts().FindAdmin(ctx, a.Name)
	if err != nil {
		s.Fail(w, err)
		return
	}
	problem := ""
	if bcrypt.CompareHashAndPassword(hash, []byte(r.FormValue("password"))) != nil {
		problem = "That isn't your password."
	} else {
		now := time.Now()
		err := twofactor.Limited(ctx, s.Accounts().AdminCodes(a.ID), now, func() error {
			step, err := twofactor.Check(secret, r.FormValue("code"), last, now)
			if err != nil {
				return err
			}
			fresh, err := s.Accounts().UseAdminTOTPStep(ctx, a.ID, step)
			if err == nil && !fresh {
				err = twofactor.ErrUsed
			}
			return err
		})
		if err != nil && !twofactor.Refused(err) {
			s.Fail(w, err)
			return
		} else if err != nil {
			problem = capitalize(err.Error()) + "."
		}
	}
	if problem != "" {
		login.Failed(s.Log, r, "admin")
		select {
		case <-time.After(failDelay):
		case <-ctx.Done():
			return
		}
		site.RedirectErr(w, r, "/me", problem)
		return
	}
	codes, hashes := twofactor.NewBackupCodes()
	if err := s.Accounts().SetAdminBackupCodes(ctx, a.ID, hashes); err != nil {
		s.Fail(w, err)
		return
	}
	s.audit(r, "make new backup codes")
	s.render(w, r, codesPage, "Backup codes", "Your login", "", codes)
}

// CheckName reports what's wrong with a new admin's name, if anything.
func CheckName(name string) error { return login.CheckName("an admin", name) }
