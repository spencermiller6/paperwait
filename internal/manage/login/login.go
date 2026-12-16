// Package login keeps the web UI behind accounts: every page needs a
// browser signed in to one, by its email and password, and shows only that
// account's feeds and settings. Accounts are made by an admin, with
// `paperwait user add` or on the admin site, or through the admin API, which
// emails a link to set the password (see links.go). An account can turn on
// two-factor login, after which logging in also asks for a code from an
// authenticator app. Signing in gives the browser a session that lasts until
// it logs out, or until the account's password is changed or two-factor
// login is turned on, which signs out its other browsers.
package login

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"paperwait/internal/manage/twofactor"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

//go:embed templates/*
var templates embed.FS

var (
	page         = site.Parse("login", templates, "templates/login.html.tmpl")
	codePage     = site.Parse("code", templates, "templates/code.html.tmpl")
	setupPage    = site.Parse("twofactor", templates, "templates/twofactor.html.tmpl")
	codesPage    = site.Parse("backupcodes", templates, "templates/backupcodes.html.tmpl")
	forgotPage   = site.Parse("forgot", templates, "templates/forgot.html.tmpl")
	passwordPage = site.Parse("password", templates, "templates/password.html.tmpl")
)

// cookie is the session cookie's name.
const cookie = "paperwait_session"

// pendingCookie is the cookie of a login waiting for its code.
const pendingCookie = "paperwait_pending"

// pendingAge is how long a login waits for its code, and maxCodes how many
// wrong ones it takes before the password has to be given again.
const (
	pendingAge = 5 * time.Minute
	maxCodes   = 5
)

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

// CheckName reports what's wrong with the name of a new one of what, such
// as "an admin", if anything.
func CheckName(what, name string) error {
	switch {
	case name == "":
		return fmt.Errorf("%s needs a name", what)
	case len(name) > 64:
		return fmt.Errorf("%s's name can't be longer than 64 characters", what)
	case strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' }):
		return fmt.Errorf("%s's name can't have spaces in it", what)
	}
	return nil
}

// noAccount is compared against when there's no account with the email, or it
// has no password, so either takes as long as a wrong password. Matching it
// never logs in.
var noAccount, _ = Hash("no account has this password")

// A Server serves the login and logout pages, and the forms that change an
// account's email and password, and keeps the rest behind them.
type Server struct {
	site.Site
	Links *Links // emails password links; nil turns Forgot password off
}

// Register adds the login and logout pages, and the account forms, to mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.logIn)
	mux.HandleFunc("POST /login/code", s.logInCode)
	mux.HandleFunc("POST /logout", s.logOut)
	mux.HandleFunc("POST /account/email", s.changeEmail)
	mux.HandleFunc("POST /account/password", s.changePassword)
	mux.HandleFunc("GET /account/two-factor", s.twoFactorPage)
	mux.HandleFunc("POST /account/two-factor", s.turnOnTwoFactor)
	mux.HandleFunc("POST /account/two-factor/off", s.turnOffTwoFactor)
	mux.HandleFunc("POST /account/two-factor/backup-codes", s.newBackupCodes)
	if s.Links != nil {
		mux.HandleFunc("GET /login/forgot", s.forgotPage)
		mux.HandleFunc("POST /login/forgot", s.forgot)
	}
	// A link already sent still works if Forgot password is turned off.
	mux.HandleFunc("GET /login/password", s.passwordPage)
	mux.HandleFunc("POST /login/password", s.setPassword)
}

// Gate sends a browser that isn't signed in to the login page, which brings
// it back to where it was going, and marks the requests of one that is with
// its account (see site.WithAccount). A suspended account only reaches
// what suspendedMay allows; the rest sends it to its Account page.
func (s *Server) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, suspended, err := s.signedIn(r)
		if err != nil {
			s.Fail(w, err)
			return
		}
		if account != 0 {
			if suspended && !suspendedMay(r) {
				http.Redirect(w, r, accountPage, http.StatusSeeOther)
				return
			}
			r = r.WithContext(site.WithAccount(r.Context(), account))
		} else if r.URL.Path != "/login" && !strings.HasPrefix(r.URL.Path, "/login/") {
			http.Redirect(w, r, "/login?"+url.Values{"next": {r.URL.RequestURI()}}.Encode(), http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// opmlPath is a feed's OPML download.
var opmlPath = regexp.MustCompile(`^/feeds/[0-9]+/opml$`)

// suspendedMay reports whether a suspended account may make request r: to
// its Account page and what's on it (its login, two-factor login, backups
// and logging out, but not restoring a backup), and its feeds' OPML.
func suspendedMay(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == accountPage, p == "/logout", strings.HasPrefix(p, "/login"):
		return true
	case p == accountPage+"/import":
		return false
	case strings.HasPrefix(p, accountPage+"/"):
		return true
	}
	return r.Method == http.MethodGet && opmlPath.MatchString(p)
}

// signedIn returns the account r's browser is signed in to, or zero, and
// whether it's suspended.
func (s *Server) signedIn(r *http.Request) (int64, bool, error) {
	c, err := r.Cookie(cookie)
	if err != nil {
		return 0, false, nil
	}
	return s.Accounts().SessionAccount(r.Context(), TokenHash(c.Value))
}

type form struct {
	Next   string
	Email  string
	Forgot bool // whether to offer Forgot password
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
		hash = noAccount
	}
	matches := bcrypt.CompareHashAndPassword(hash, []byte(r.FormValue("password"))) == nil
	if !matches || !account.HasPassword {
		Failed(s.Log, r, "accounts")
		if !s.wait(r) {
			return
		}
		s.render(w, r, form{Next: next, Email: email}, "That email and password don't match an account.")
		return
	}
	if account.TwoFactor {
		if err := s.startPending(w, r, account.ID); err != nil {
			s.Fail(w, err)
			return
		}
		s.renderCode(w, r, next, "")
		return
	}
	if err := s.startSession(w, r, account.ID); err != nil {
		s.Fail(w, err)
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// startPending remembers that the browser gave the account's password, and
// still has to give a code.
func (s *Server) startPending(w http.ResponseWriter, r *http.Request, account int64) error {
	value := NewToken()
	if err := s.Accounts().AddPendingLogin(r.Context(), account, TokenHash(value)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: pendingCookie, Value: value, Path: "/login", MaxAge: int(pendingAge.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return nil
}

// logInCode finishes a login waiting for its code.
func (s *Server) logInCode(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.FormValue("next"))
	again := "/login?" + url.Values{"next": {next}}.Encode()
	ctx := r.Context()
	c, err := r.Cookie(pendingCookie)
	var account int64
	if err == nil {
		if account, err = s.Accounts().PendingLogin(ctx, TokenHash(c.Value), time.Now().Add(-pendingAge)); err != nil {
			s.Fail(w, err)
			return
		}
	}
	if account == 0 {
		site.RedirectErr(w, r, again, "That took too long. Log in again.")
		return
	}
	const tooMany = "Too many wrong codes. Log in again."
	// Counted before it's checked, so codes sent all at once can't get past
	// the limit.
	left, ok, err := s.Accounts().TryPendingLogin(ctx, TokenHash(c.Value), maxCodes)
	if err != nil {
		s.Fail(w, err)
		return
	}
	if !ok {
		site.RedirectErr(w, r, again, tooMany)
		return
	}
	backup, err := s.verify(ctx, account, r.FormValue("code"))
	if err != nil && !twofactor.Wrong(err) && !errors.Is(err, twofactor.ErrUsed) {
		s.Fail(w, err)
		return
	}
	if err != nil {
		Failed(s.Log, r, "accounts")
		if !s.wait(r) {
			return
		}
		if left == 0 {
			clearPending(w)
			site.RedirectErr(w, r, again, tooMany)
			return
		}
		s.renderCode(w, r, next, capitalize(err.Error())+".")
		return
	}
	if err := s.Accounts().DeletePendingLogin(ctx, TokenHash(c.Value)); err != nil {
		s.Fail(w, err)
		return
	}
	clearPending(w)
	if err := s.startSession(w, r, account); err != nil {
		s.Fail(w, err)
		return
	}
	if !backup {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	codes, err := s.Accounts().BackupCodesLeft(ctx, account)
	if err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, next, backupNotice(codes))
}

// backupNotice tells how many backup codes are left after using one.
func backupNotice(left int) string {
	switch left {
	case 0:
		return "You used your last backup code. Make new ones on the Account page."
	case 1:
		return "You used a backup code; 1 is left. Make new ones on the Account page."
	}
	return fmt.Sprintf("You used a backup code; %d are left.", left)
}

// errOff is verify's error for an account without two-factor login.
var errOff = errors.New("two-factor login is off")

// verify checks input as a code from the account's app, or one of its
// backup codes, using it up; see twofactor.Verify.
func (s *Server) verify(ctx context.Context, account int64, input string) (backup bool, err error) {
	secret, last, err := s.Accounts().TOTPSecret(ctx, account)
	if err != nil {
		return false, err
	}
	if secret == "" {
		return false, errOff
	}
	return twofactor.Verify(secret, input, last, time.Now(),
		func(step int64) (bool, error) { return s.Accounts().UseTOTPStep(ctx, account, step) },
		func(hash string) (bool, error) { return s.Accounts().UseBackupCode(ctx, account, hash) })
}

func clearPending(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: pendingCookie, Path: "/login", MaxAge: -1, HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode})
}

func (s *Server) renderCode(w http.ResponseWriter, r *http.Request, next, problem string) {
	s.Render(w, r, codePage, site.Page{Title: "Log in", Bare: true, Error: problem, Data: form{Next: next}})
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
	value := NewToken()
	if err := s.Accounts().AddSession(r.Context(), account, TokenHash(value)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: value, Path: "/", MaxAge: int(cookieAge.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return nil
}

// Failed logs a wrong password or code given to where ("accounts" or
// "admin"), by the address it came from, in the form fail2ban looks for
// (see deploy/fail2ban), so it can ban an address that keeps guessing.
func Failed(log *slog.Logger, r *http.Request, where string) {
	log.Warn("login failed", "ip", site.ClientIP(r), "site", where)
}

// NewToken is a new random token for a cookie.
func NewToken() string {
	token := make([]byte, 32)
	rand.Read(token)
	return base64.RawURLEncoding.EncodeToString(token)
}

func (s *Server) logOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookie); err == nil {
		if err := s.Accounts().DeleteSession(r.Context(), TokenHash(c.Value)); err != nil {
			s.Fail(w, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: cookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// accountPage is where the account forms are, and come back to.
const accountPage = "/account"

// checkCurrent reports whether the form's current_password is the signed-in
// account's, redirecting back with a problem and returning false if it isn't.
func (s *Server) checkCurrent(w http.ResponseWriter, r *http.Request) bool {
	return s.checkCurrentTo(w, r, accountPage)
}

// checkCurrentTo is checkCurrent, redirecting to back.
func (s *Server) checkCurrentTo(w http.ResponseWriter, r *http.Request, back string) bool {
	hash, err := s.Accounts().PasswordHash(r.Context(), site.AccountOf(r.Context()))
	if err != nil {
		s.Fail(w, err)
		return false
	}
	if hash == nil || bcrypt.CompareHashAndPassword(hash, []byte(r.FormValue("current_password"))) != nil {
		Failed(s.Log, r, "accounts")
		if s.wait(r) {
			site.RedirectErr(w, r, back, "That isn't your current password.")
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
		keep = TokenHash(c.Value)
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
	f.Forgot = s.Links != nil
	s.Render(w, r, page, site.Page{Title: "Log in", Bare: true, Error: problem, Data: f})
}

// TokenHash is what the store keeps of a token, so a copy of the database
// can't be used to sign in.
func TokenHash(token string) string {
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

// twoFactorPage offers a new secret to turn on two-factor login with, as a
// QR code to scan. Nothing is saved until a code from it is given back.
func (s *Server) twoFactorPage(w http.ResponseWriter, r *http.Request) {
	account, err := s.Accounts().GetAccount(r.Context(), site.AccountOf(r.Context()))
	if err != nil {
		s.Fail(w, err)
		return
	}
	if account.TwoFactor {
		http.Redirect(w, r, accountPage, http.StatusSeeOther)
		return
	}
	key, err := twofactor.New(account.Email)
	if err != nil {
		s.Fail(w, err)
		return
	}
	qr, err := key.QRDataURI()
	if err != nil {
		s.Fail(w, err)
		return
	}
	s.Render(w, r, setupPage, site.Page{Title: "Two-factor login", Nav: "account", Private: true,
		Parent: &site.Link{URL: accountPage, Label: "Account"}, Data: struct {
			Secret string
			QR     template.URL
			Email  string
		}{key.Secret(), template.URL(qr), account.Email}})
}

// turnOnTwoFactor saves the secret the form was given, once a code from it
// and the current password show it's been set up, and signs out the
// account's other browsers. It shows the account's new backup codes.
func (s *Server) turnOnTwoFactor(w http.ResponseWriter, r *http.Request) {
	const back = "/account/two-factor"
	secret := r.FormValue("secret")
	step, err := twofactor.Check(secret, r.FormValue("code"), 0, time.Now())
	if twofactor.Wrong(err) {
		site.RedirectErr(w, r, back, "That isn't the code your app shows. Scan this new QR code and try again.")
		return
	} else if err != nil {
		s.Fail(w, err)
		return
	}
	if !s.checkCurrentTo(w, r, back) {
		return
	}
	var keep string
	if c, err := r.Cookie(cookie); err == nil {
		keep = TokenHash(c.Value)
	}
	codes, hashes := twofactor.NewBackupCodes()
	if err := s.Accounts().SetTOTPSecret(r.Context(), site.AccountOf(r.Context()), secret, step, hashes, keep); err != nil {
		s.Fail(w, err)
		return
	}
	s.renderBackupCodes(w, r, "Two-factor login is on. Your other browsers are signed out.", codes)
}

// newBackupCodes replaces the account's backup codes, given the current
// password and a code, and shows the new ones.
func (s *Server) newBackupCodes(w http.ResponseWriter, r *http.Request) {
	ctx, account := r.Context(), site.AccountOf(r.Context())
	if !s.checkCurrent(w, r) || !s.checkCode(w, r) {
		return
	}
	codes, hashes := twofactor.NewBackupCodes()
	if err := s.Accounts().SetBackupCodes(ctx, account, hashes); err != nil {
		s.Fail(w, err)
		return
	}
	s.renderBackupCodes(w, r, "Here are your new backup codes. The old ones no longer work.", codes)
}

func (s *Server) renderBackupCodes(w http.ResponseWriter, r *http.Request, notice string, codes []string) {
	s.Render(w, r, codesPage, site.Page{Title: "Backup codes", Nav: "account", Private: true,
		Parent: &site.Link{URL: accountPage, Label: "Account"}, Data: struct {
			Notice string
			Codes  []string
		}{notice, codes}})
}

// checkCode reports whether the form's code is from the account's app or
// one of its backup codes, using it up, redirecting back with a problem and
// returning false if it isn't.
func (s *Server) checkCode(w http.ResponseWriter, r *http.Request) bool {
	_, err := s.verify(r.Context(), site.AccountOf(r.Context()), r.FormValue("code"))
	if err == nil {
		return true
	}
	if !twofactor.Wrong(err) && !errors.Is(err, twofactor.ErrUsed) && !errors.Is(err, errOff) {
		s.Fail(w, err)
		return false
	}
	Failed(s.Log, r, "accounts")
	if s.wait(r) {
		site.RedirectErr(w, r, accountPage, capitalize(err.Error())+".")
	}
	return false
}

// turnOffTwoFactor turns two-factor login off, given the current password
// and a code, deleting the backup codes.
func (s *Server) turnOffTwoFactor(w http.ResponseWriter, r *http.Request) {
	ctx, account := r.Context(), site.AccountOf(r.Context())
	if !s.checkCurrent(w, r) || !s.checkCode(w, r) {
		return
	}
	if err := s.Accounts().SetTOTPSecret(ctx, account, "", 0, nil, ""); err != nil {
		s.Fail(w, err)
		return
	}
	site.Redirect(w, r, accountPage, "Two-factor login is off.")
}
