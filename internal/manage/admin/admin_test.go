package admin

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"paperwait/internal/builder"
	"paperwait/internal/builder/fetch"
	"paperwait/internal/manage/login"
	"paperwait/internal/manage/twofactor"
	"paperwait/internal/store"
)

type response struct {
	code     int
	body     string
	location string
	cookie   string // the admin cookie it sets, if any
}

func do(t *testing.T, h http.Handler, method, path, session string, form url.Values) response {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: cookie, Value: session})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	r := response{code: rec.Code, body: rec.Body.String(), location: rec.Header().Get("Location")}
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookie {
			r.cookie = c.Value
		}
	}
	return r
}

// backupCode is the admin's one backup code.
const backupCode = "abcde-12345"

var backupHash, _ = twofactor.HashBackupCode(backupCode)

// setup is an admin site with one admin, "boss", whose password is "pw"
// and whose backup code is backupCode, and the secret its codes come from.
func setup(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := twofactor.New("boss")
	if err != nil {
		t.Fatal(err)
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte("pw"), bcrypt.MinCost)
	if _, err := st.AddAdmin(ctx, "boss", hash, key.Secret(), 0, []string{backupHash}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return Handler(st, &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log}, nil, log), st, key.Secret()
}

func TestLogin(t *testing.T) {
	h, st, secret := setup(t)
	now := time.Now()

	if r := do(t, h, "GET", "/", "", nil); r.location != "/login" {
		t.Fatalf("signed out: got %d to %q, want the login page", r.code, r.location)
	}
	if r := do(t, h, "POST", "/accounts", "", url.Values{"email": {"x@example.com"}}); !strings.HasPrefix(r.location, "/login?err=") {
		t.Fatalf("signed-out post: got to %q, want the login page saying so", r.location)
	}
	// A session from the accounts' site is no use here.
	if r := do(t, h, "GET", "/", "anything", nil); r.location != "/login" {
		t.Fatalf("made-up session: got to %q", r.location)
	}

	code := twofactor.Code(secret, now)
	for _, wrong := range []url.Values{
		{"name": {"boss"}, "password": {"wrong"}, "code": {code}},
		{"name": {"nobody"}, "password": {"pw"}, "code": {code}},
		{"name": {"boss"}, "password": {"pw"}, "code": {"000000"}},
		{"name": {"boss"}, "password": {"pw"}},
	} {
		if r := do(t, h, "POST", "/login", "", wrong); r.cookie != "" || !strings.Contains(r.body, "don&#39;t match an admin") {
			t.Fatalf("%v: got a session, or no error", wrong)
		}
	}
	r := do(t, h, "POST", "/login", "", url.Values{"name": {"Boss"}, "password": {"pw"}, "code": {code}})
	if r.cookie == "" || r.location != "/" {
		t.Fatalf("right name, password and code: got %d to %q, no session", r.code, r.location)
	}
	session := r.cookie
	if r := do(t, h, "GET", "/", session, nil); r.code != http.StatusOK || !strings.Contains(r.body, "Signed in as boss for 15 minutes") {
		t.Fatalf("signed in: got %d, or no session time", r.code)
	}
	if r := do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {"pw"}, "code": {code}}); r.cookie != "" ||
		!strings.Contains(r.body, "used already") {
		t.Fatal("a code logged in twice")
	}

	// A backup code works once in place of a code.
	r = do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {"pw"}, "code": {"ABCDE 12345"}})
	if r.cookie == "" || !strings.Contains(r.location, "backup+code") {
		t.Fatalf("backup code: got %d to %q, no session or notice", r.code, r.location)
	}
	if r := do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {"pw"}, "code": {backupCode}}); r.cookie != "" {
		t.Fatal("a backup code logged in twice")
	}
	if r := do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {"wrong"}, "code": {backupCode}}); r.cookie != "" {
		t.Fatal("a backup code logged in without the password")
	}

	// Sessions end on time, however much they're used.
	if err := st.AddAdminSession(context.Background(), 1, tokenHash("old"), now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "GET", "/", "old", nil); r.location != "/login" {
		t.Fatalf("ended session: got %d to %q", r.code, r.location)
	}

	if r := do(t, h, "POST", "/logout", session, url.Values{}); r.location != "/login" {
		t.Fatalf("logout: got to %q", r.location)
	}
	if r := do(t, h, "GET", "/", session, nil); r.location != "/login" {
		t.Fatal("still signed in after logging out")
	}
}

// signIn adds a session for the admin, as logging in would.
func signIn(t *testing.T, st *store.Store) string {
	t.Helper()
	if err := st.AddAdminSession(context.Background(), 1, tokenHash("s"), time.Now().Add(SessionLength)); err != nil {
		t.Fatal(err)
	}
	return "s"
}

func TestAccounts(t *testing.T) {
	h, st, _ := setup(t)
	ctx := context.Background()
	session := signIn(t, st)

	add := func(email, pw, again string) response {
		return do(t, h, "POST", "/accounts", session, url.Values{"email": {email}, "password": {pw}, "again": {again}})
	}
	for _, bad := range [][3]string{{"not an email", "pw", "pw"}, {"a@example.com", "pw", "other"}, {"a@example.com", "", ""}} {
		if r := add(bad[0], bad[1], bad[2]); !strings.Contains(r.location, "err=") {
			t.Fatalf("adding %q: got to %q, want an error", bad, r.location)
		}
	}
	if r := add("A Person <a@example.com>", "secret", "secret"); strings.Contains(r.location, "err=") {
		t.Fatalf("adding: got to %q", r.location)
	}
	if r := add("A@example.com", "secret", "secret"); !strings.Contains(r.location, "already") {
		t.Fatalf("adding it again: got to %q", r.location)
	}
	acc, hash, err := st.FindAccount(ctx, "a@example.com")
	if err != nil || bcrypt.CompareHashAndPassword(hash, []byte("secret")) != nil {
		t.Fatalf("added account: %v, or the wrong password", err)
	}
	if r := do(t, h, "GET", "/", session, nil); !strings.Contains(r.body, "a@example.com") || !strings.Contains(r.body, "0 feeds") {
		t.Fatal("the list doesn't show the account")
	}
	page := "/accounts/" + strconv.FormatInt(acc.ID, 10)
	if r := do(t, h, "GET", page, session, nil); r.code != http.StatusOK || !strings.Contains(r.body, "It's off") {
		t.Fatalf("account page: got %d", r.code)
	}
	if r := do(t, h, "GET", "/accounts/999", session, nil); r.code != http.StatusNotFound {
		t.Fatalf("no such account: got %d", r.code)
	}

	if err := st.AddSession(ctx, acc.ID, "browser"); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "POST", page+"/password", session, url.Values{"password": {"new"}, "again": {"nope"}}); !strings.Contains(r.location, "err=") {
		t.Fatal("set a password that didn't match")
	}
	if r := do(t, h, "POST", page+"/password", session, url.Values{"password": {"new"}, "again": {"new"}}); strings.Contains(r.location, "err=") {
		t.Fatalf("setting password: got to %q", r.location)
	}
	if _, hash, _ := st.FindAccount(ctx, "a@example.com"); bcrypt.CompareHashAndPassword(hash, []byte("new")) != nil {
		t.Fatal("the password didn't change")
	}
	if id, _, _ := st.SessionAccount(ctx, "browser"); id != 0 {
		t.Fatal("the account's browser is still signed in")
	}

	if err := st.SetTOTPSecret(ctx, acc.ID, "JBSWY3DPEHPK3PXP", 1, []string{backupHash}, ""); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "POST", page+"/two-factor/off", session, url.Values{}); strings.Contains(r.location, "err=") {
		t.Fatalf("turning off two-factor: got to %q", r.location)
	}
	if acc, _ := st.GetAccount(ctx, acc.ID); acc.TwoFactor {
		t.Fatal("two-factor login is still on")
	}
	if n, _ := st.BackupCodesLeft(ctx, acc.ID); n != 0 {
		t.Fatalf("%d backup codes are left after turning it off", n)
	}

	// Suspending keeps the account's browsers signed in; resuming undoes it.
	if err := st.AddSession(ctx, acc.ID, "browser"); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "POST", page+"/suspend", session, url.Values{}); r.location != page+"?msg=Suspended+a%40example.com.#suspend" {
		t.Fatalf("suspending: got to %q", r.location)
	}
	if acc, _ := st.GetAccount(ctx, acc.ID); !acc.Suspended {
		t.Fatal("the account isn't suspended")
	}
	if id, _, _ := st.SessionAccount(ctx, "browser"); id != acc.ID {
		t.Fatal("suspending signed the account's browser out")
	}
	if r := do(t, h, "GET", "/", session, nil); !strings.Contains(r.body, "· suspended") {
		t.Fatal("the list doesn't show it's suspended")
	}
	if r := do(t, h, "GET", page, session, nil); !strings.Contains(r.body, `action="`+page+`/resume"`) ||
		strings.Contains(r.body, `action="`+page+`/suspend"`) {
		t.Fatal("the account page doesn't offer Resume alone")
	}
	do(t, h, "POST", page+"/resume", session, url.Values{})
	if acc, _ := st.GetAccount(ctx, acc.ID); acc.Suspended {
		t.Fatal("the account is still suspended")
	}
	if r := do(t, h, "GET", page, session, nil); !strings.Contains(r.body, `action="`+page+`/suspend"`) {
		t.Fatal("the account page doesn't offer Suspend once resumed")
	}

	if _, err := st.As(acc.ID).CreateFeed(ctx, "Morning", "0 6 * * *"); err != nil {
		t.Fatal(err)
	}
	if r := do(t, h, "POST", page+"/delete", session, url.Values{"email": {"b@example.com"}}); !strings.Contains(r.location, "err=") {
		t.Fatal("deleted without the right email")
	}
	if r := do(t, h, "POST", page+"/delete", session, url.Values{"email": {" A@EXAMPLE.com "}}); strings.Contains(r.location, "err=") {
		t.Fatalf("deleting: got to %q", r.location)
	}
	if _, err := st.GetAccount(ctx, acc.ID); err == nil {
		t.Fatal("the account is still there")
	}
	if feeds, _ := st.ListFeeds(ctx); len(feeds) != 0 {
		t.Fatalf("its feeds are still there: %v", feeds)
	}
}

// mailer keeps what it's asked to send, or fails with err.
type mailer struct {
	to, subject, text string // the last email's
	err               error
}

func (m *mailer) Mail(_ context.Context, to, subject, text string) error {
	if m.err != nil {
		return m.err
	}
	m.to, m.subject, m.text = to, subject, text
	return nil
}

func TestInvite(t *testing.T) {
	h, st, _ := setup(t)
	ctx, session := context.Background(), signIn(t, st)
	if r := do(t, h, "GET", "/", session, nil); !strings.Contains(r.body, `name="password"`) || strings.Contains(r.body, "Send invite") {
		t.Fatal("without email set up, adding an account doesn't ask for its password")
	}

	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, nil))
	m := &mailer{}
	h = Handler(st, &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log},
		&login.Links{Mail: m, URL: "https://paperwait.example.com"}, log)
	if r := do(t, h, "GET", "/", session, nil); strings.Contains(r.body, `name="password"`) || !strings.Contains(r.body, "Send invite") {
		t.Fatal("with email set up, adding an account still asks for its password")
	}
	invite := func(email string) response {
		return do(t, h, "POST", "/accounts", session, url.Values{"email": {email}})
	}
	if r := invite("not an email"); !strings.Contains(r.location, "err=") {
		t.Fatalf("a bad email: got to %q, want an error", r.location)
	}

	// An email that can't be sent leaves no account, so it can be tried again.
	m.err = errors.New("the mail server is down")
	if r := invite("a@example.com"); !strings.Contains(r.location, "err=") || !strings.Contains(r.location, "mail+server+is+down") {
		t.Fatalf("failing to send: got to %q, want an error saying why", r.location)
	}
	if _, _, err := st.FindAccount(ctx, "a@example.com"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failing to send left an account: %v", err)
	}
	m.err = nil

	if r := invite("a@example.com"); strings.Contains(r.location, "err=") {
		t.Fatalf("inviting: got to %q", r.location)
	}
	if m.to != "a@example.com" || !strings.Contains(m.text, "https://paperwait.example.com/login/password?token=") {
		t.Fatalf("the email to %q has no link: %s", m.to, m.text)
	}
	if _, hash, err := st.FindAccount(ctx, "a@example.com"); err != nil || len(hash) != 0 {
		t.Fatalf("invited account: %v, or it has a password already", err)
	}
	if !strings.Contains(buf.String(), `action="invite account" account=a@example.com`) || strings.Contains(buf.String(), "token=") {
		t.Fatalf("the log should have the invite and not its link: %s", buf.String())
	}
	if r := invite("A@example.com"); !strings.Contains(r.location, "already") {
		t.Fatalf("inviting it again: got to %q", r.location)
	}
}

func TestSendLink(t *testing.T) {
	plain, st, _ := setup(t)
	ctx, session := context.Background(), signIn(t, st)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &mailer{}
	h := Handler(st, &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log},
		&login.Links{Mail: m, URL: "https://paperwait.example.com"}, log)
	acc, err := st.AddAccount(ctx, "a@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	page := "/accounts/" + strconv.FormatInt(acc.ID, 10)
	send := func(h http.Handler) response { return do(t, h, "POST", page+"/password/link", session, url.Values{}) }

	// Without email set up, there's no link to send.
	if r := do(t, plain, "GET", page, session, nil); strings.Contains(r.body, "/password/link") {
		t.Fatal("offers to send a link without email set up")
	}
	if r := send(plain); r.code != http.StatusNotFound {
		t.Fatalf("sending without email set up: got %d, want 404", r.code)
	}
	if r := do(t, plain, "GET", "/", session, nil); !strings.Contains(r.body, "no password: can't log in") {
		t.Fatal("without email set up, the list doesn't say it can't log in")
	}

	// One without a password is sent its welcome again.
	if r := do(t, h, "GET", "/", session, nil); !strings.Contains(r.body, "invited, hasn't set a password yet") {
		t.Fatal("the list doesn't say it's invited")
	}
	if r := do(t, h, "GET", page, session, nil); !strings.Contains(r.body, "Resend invite") || strings.Contains(r.body, "Send password reset") {
		t.Fatal("the account page doesn't offer Resend invite alone")
	}
	if r := send(h); strings.Contains(r.location, "err=") {
		t.Fatalf("resending: got to %q", r.location)
	}
	_, token, _ := strings.Cut(m.text, "?token=")
	token, _, _ = strings.Cut(token, "\n")
	if m.to != "a@example.com" || m.subject != "Set your Paperwait password" || token == "" {
		t.Fatalf("resent %q to %q: %s", m.subject, m.to, m.text)
	}

	// Another straight after has to wait, and the one sent still works.
	m.to = ""
	if r := send(h); !strings.Contains(r.location, "err=") || !strings.Contains(r.location, "5+minutes") || m.to != "" {
		t.Fatalf("sending again straight away: got to %q, emailing %q", r.location, m.to)
	}
	hash, _ := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if id, err := st.UsePasswordLink(ctx, login.TokenHash(token), time.Now().Add(-login.LinkAge), hash); err != nil || id != acc.ID {
		t.Fatalf("using the link: account %d, %v", id, err)
	}

	// One with a password is sent a reset, which changes nothing yet.
	if r := do(t, h, "GET", page, session, nil); !strings.Contains(r.body, "Send password reset") || strings.Contains(r.body, "Resend invite") {
		t.Fatal("the account page doesn't offer Send password reset alone")
	}
	if r := do(t, h, "GET", "/", session, nil); strings.Contains(r.body, "hasn't set a password yet") {
		t.Fatal("the list still says it has no password")
	}
	if r := send(h); strings.Contains(r.location, "err=") || m.subject != "Reset your Paperwait password" {
		t.Fatalf("sending a reset: got to %q, sending %q", r.location, m.subject)
	}
	if _, now, _ := st.FindAccount(ctx, "a@example.com"); string(now) != string(hash) {
		t.Fatal("sending a reset changed the password")
	}

	other, err := st.AddAccount(ctx, "b@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	m.err = errors.New("the mail server is down")
	if r := do(t, h, "POST", "/accounts/"+strconv.FormatInt(other.ID, 10)+"/password/link", session, url.Values{}); !strings.Contains(r.location, "err=") ||
		!strings.Contains(r.location, "mail+server+is+down") {
		t.Fatalf("failing to send: got to %q, want an error saying why", r.location)
	}
}

func TestOwnBackupCodes(t *testing.T) {
	h, st, secret := setup(t)
	session := signIn(t, st)
	if r := do(t, h, "GET", "/me", session, nil); r.code != http.StatusOK || !strings.Contains(r.body, "You have 1 backup code left") {
		t.Fatalf("your login: got %d", r.code)
	}
	now := time.Now()
	for _, bad := range []url.Values{
		{"password": {"wrong"}, "code": {twofactor.Code(secret, now)}},
		{"password": {"pw"}, "code": {"000000"}},
		{"password": {"pw"}, "code": {backupCode}}, // a backup code can't make more
	} {
		if r := do(t, h, "POST", "/me/backup-codes", session, bad); !strings.HasPrefix(r.location, "/me?err=") {
			t.Fatalf("%v: got %d to %q, want an error", bad, r.code, r.location)
		}
	}
	r := do(t, h, "POST", "/me/backup-codes", session, url.Values{"password": {"pw"}, "code": {twofactor.Code(secret, now)}})
	_, list, _ := strings.Cut(r.body, `<pre class="codes">`)
	list, _, _ = strings.Cut(list, "</pre>")
	codes := strings.Fields(list)
	if r.code != http.StatusOK || len(codes) != twofactor.BackupCodes {
		t.Fatalf("new codes: got %d with %d codes", r.code, len(codes))
	}
	if r := do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {"pw"}, "code": {backupCode}}); r.cookie != "" {
		t.Fatal("the old backup code still works")
	}
	if r := do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {"pw"}, "code": {codes[0]}}); r.cookie == "" {
		t.Fatal("a new backup code doesn't work")
	}
	if r := do(t, h, "POST", "/me/backup-codes", "", url.Values{"password": {"pw"}}); !strings.HasPrefix(r.location, "/login") {
		t.Fatal("made codes without being signed in")
	}
}

// Too many wrong codes make an admin wait, to log in or to make new backup
// codes; the wrong password never does.
func TestTooManyCodes(t *testing.T) {
	h, st, secret := setup(t)
	session := signIn(t, st)
	logIn := func(pw, code string) response {
		return do(t, h, "POST", "/login", "", url.Values{"name": {"boss"}, "password": {pw}, "code": {code}})
	}
	for range 7 {
		logIn("wrong", "000000")
	}
	for range 5 {
		if r := logIn("pw", "000000"); !strings.Contains(r.body, "don&#39;t match an admin") {
			t.Fatalf("a wrong code: %s", r.body)
		}
	}
	const wait = "Too many wrong codes: try again in 1 minute."
	if r := logIn("pw", "000000"); !strings.Contains(r.body, wait) {
		t.Error("the 6th wrong code should make the next wait")
	}
	code := twofactor.Code(secret, time.Now())
	if r := logIn("pw", code); r.cookie != "" || !strings.Contains(r.body, wait) {
		t.Error("the right code should have to wait too")
	}
	if r := do(t, h, "POST", "/me/backup-codes", session, url.Values{"password": {"pw"}, "code": {code}}); !strings.Contains(r.location, "Too+many+wrong+codes") {
		t.Errorf("new backup codes: got %d to %q, want to wait", r.code, r.location)
	}
}

func TestFailedLoginLogged(t *testing.T) {
	_, st, _ := setup(t)
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, nil))
	h := Handler(st, &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log}, nil, log)
	req := httptest.NewRequest("POST", "/login", strings.NewReader("name=boss&password=wrong&code=000000"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "127.0.0.1:4000"
	req.Header.Set("X-Real-IP", "203.0.113.9")
	h.ServeHTTP(httptest.NewRecorder(), req)
	// deploy/fail2ban/filter.d/paperwait.conf looks for this.
	if !strings.Contains(buf.String(), `msg="login failed" ip=203.0.113.9 site=admin`) {
		t.Fatalf("log: %s", buf.String())
	}
}

func TestActionsLogged(t *testing.T) {
	_, st, _ := setup(t)
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, nil))
	h := Handler(st, &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log}, nil, log)
	do(t, h, "POST", "/accounts", signIn(t, st), url.Values{"email": {"a@example.com"}, "password": {"pw"}, "again": {"pw"}})
	if !strings.Contains(buf.String(), `msg="admin action" admin=boss ip=192.0.2.1 action="add account" account=a@example.com`) {
		t.Fatalf("log: %s", buf.String())
	}
}

func TestCrossSitePost(t *testing.T) {
	h, st, _ := setup(t)
	req := httptest.NewRequest("POST", "/accounts", strings.NewReader("email=x%40example.com&password=pw&again=pw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.AddCookie(&http.Cookie{Name: cookie, Value: signIn(t, st)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site post: got %d, want 403", rec.Code)
	}
}

func TestCheckName(t *testing.T) {
	for name, ok := range map[string]bool{"boss": true, "": false, "two words": false, strings.Repeat("x", 65): false} {
		if err := CheckName(name); (err == nil) != ok {
			t.Errorf("%q: got %v", name, err)
		}
	}
}

func TestStaticWithoutLogin(t *testing.T) {
	h, _, _ := setup(t)
	if r := do(t, h, "GET", "/static/favicon.svg", "", nil); r.code != http.StatusOK || !strings.HasPrefix(r.body, "<svg") {
		t.Errorf("icon while signed out: got %d", r.code)
	}
	if r := do(t, h, "GET", "/me", "", nil); r.code != http.StatusSeeOther {
		t.Errorf("a page while signed out: got %d, want a redirect", r.code)
	}
}
