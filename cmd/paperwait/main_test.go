package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"paperwait/internal/manage/accounts"
	"paperwait/internal/store"
)

const me = "me@example.com"

// newDB makes a database with one account, me, and returns its path.
func newDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := accounts.Add(context.Background(), st, me, "a long test password"); err != nil {
		t.Fatal(err)
	}
	return path
}

// cli runs paperwait with args on the database at db, with input on its
// standard input, and returns what it printed to standard output.
func cli(t *testing.T, db, input string, args ...string) (string, error) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(in, input)
	in.Seek(0, io.SeekStart)
	stdout, stdin := os.Stdout, os.Stdin
	os.Stdout, os.Stdin = out, in
	defer func() { os.Stdout, os.Stdin = stdout, stdin }()

	runErr := run(append([]string{"-db", db}, args...))
	printed, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(printed), runErr
}

// mine runs a command on me's feeds, failing the test if it fails.
func mine(t *testing.T, db string, args ...string) string {
	t.Helper()
	out, err := cli(t, db, "", append([]string{"-user", me}, args...)...)
	if err != nil {
		t.Fatalf("paperwait %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// failsWith runs a command on me's feeds, which should fail with want in
// the error.
func failsWith(t *testing.T, db, want string, args ...string) {
	t.Helper()
	_, err := cli(t, db, "", append([]string{"-user", me}, args...)...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("paperwait %s: %v, want %q", strings.Join(args, " "), err, want)
	}
}

// rss serves a feed with one story.
func rss(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		io.WriteString(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Wire</title>
			<item><guid>`+r.URL.Path+`</guid><title>news</title><link>https://example.com/1</link></item></channel></rss>`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWhichAccount(t *testing.T) {
	db := newDB(t)
	if _, err := cli(t, db, "", "feed", "list"); err == nil || !strings.Contains(err.Error(), "-user EMAIL") {
		t.Errorf("feed list without -user: %v", err)
	}
	if _, err := cli(t, db, "", "-user", "nobody@example.com", "feed", "list"); err == nil || !strings.Contains(err.Error(), "no account") {
		t.Errorf("feed list for no account: %v", err)
	}
	if _, err := cli(t, db, "", "-user", me, "user", "list"); err == nil || !strings.Contains(err.Error(), "doesn't take -user") {
		t.Errorf("user list with -user: %v", err)
	}
	if _, err := cli(t, db, "", "nope"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("unknown command: %v", err)
	}
}

func TestFeedCommands(t *testing.T) {
	db := newDB(t)
	if out := mine(t, db, "feed", "add", "Morning"); out != "created feed \"Morning\"\n" {
		t.Errorf("feed add: %q", out)
	}
	mine(t, db, "feed", "add", "Evening", "-schedule", "0 18 * * 1-5", "-tz", "Europe/Berlin")
	failsWith(t, db, "already", "feed", "add", "Morning")
	failsWith(t, db, "a feed needs a name", "feed", "add", "  ")
	failsWith(t, db, "invalid schedule", "feed", "add", "Bad", "-schedule", "every day")
	failsWith(t, db, "invalid timezone", "feed", "add", "Bad", "-tz", "Mars/Base")

	mine(t, db, "feed", "set", "Morning", "-schedule", "30 7 * * *", "-deliver", "email")
	failsWith(t, db, "invalid schedule", "feed", "set", "Morning", "-schedule", "every day")
	failsWith(t, db, "not found", "feed", "set", "Nope", "-tz", "UTC")
	out := mine(t, db, "feed", "list")
	for _, want := range []string{"Morning  30 7 * * *", "Evening  0 18 * * 1-5  Europe/Berlin"} {
		if !strings.Contains(out, want) {
			t.Errorf("feed list should have %q: %s", want, out)
		}
	}

	mine(t, db, "feed", "rm", "Evening")
	if out := mine(t, db, "feed", "list"); strings.Contains(out, "Evening") {
		t.Errorf("feed rm left it: %s", out)
	}
	failsWith(t, db, "unknown feed command", "feed", "nope")
}

func TestSourceCommands(t *testing.T) {
	db := newDB(t)
	srv := rss(t)
	a, b := srv.URL+"/a.xml", srv.URL+"/b.xml"
	mine(t, db, "feed", "add", "Morning")
	mine(t, db, "feed", "add", "Evening")

	// A new source is fetched straight away.
	if out := mine(t, db, "source", "add", "Morning", a); out != "added Wire (1 new stories)\n" {
		t.Errorf("source add: %q", out)
	}
	if out := mine(t, db, "source", "add", "Morning", a); out != "already in feed\n" {
		t.Errorf("source add twice: %q", out)
	}
	if out := mine(t, db, "source", "add", "Morning", "http://127.0.0.1:1/feed"); !strings.HasPrefix(out, "added http://127.0.0.1:1/feed, but fetching it failed: ") {
		t.Errorf("source add, unreachable: %q", out)
	}
	failsWith(t, db, "isn't a web address", "source", "add", "Morning", "ftp://example.com/feed")
	failsWith(t, db, "not found", "source", "add", "Nope", b)
	mine(t, db, "source", "add", "Morning", b)
	out := mine(t, db, "source", "list", "Morning")
	if !strings.Contains(out, a) || !strings.Contains(out, b) || !strings.Contains(out, "error: ") {
		t.Errorf("source list: %s", out)
	}

	// Copying leaves them in both; moving takes them out of the first.
	if out := mine(t, db, "source", "cp", "Morning", "Evening", a); out != "copied 1 to Evening\n" {
		t.Errorf("source cp: %q", out)
	}
	if out := mine(t, db, "source", "mv", "Morning", "Evening", a, b); out != "moved 1 to Evening\nskipped "+a+": already in Evening\n" {
		t.Errorf("source mv: %q", out)
	}
	failsWith(t, db, "not found", "source", "cp", "Morning", "Evening", "https://example.com/none")
	if out := mine(t, db, "source", "list", "Evening"); !strings.Contains(out, a) || !strings.Contains(out, b) {
		t.Errorf("Evening after cp and mv: %s", out)
	}

	mine(t, db, "source", "rm", "Evening", a)
	if out := mine(t, db, "source", "list", "Evening"); strings.Contains(out, a) {
		t.Errorf("source rm left it: %s", out)
	}
	failsWith(t, db, "unknown source command", "source", "nope")
}

func TestImportExport(t *testing.T) {
	db := newDB(t)
	srv := rss(t)
	mine(t, db, "feed", "add", "Morning")
	mine(t, db, "source", "add", "Morning", srv.URL+"/a.xml")
	mine(t, db, "source", "add", "Morning", srv.URL+"/b.xml")

	// Export writes OPML, to standard output or a file.
	if out := mine(t, db, "export", "Morning"); !strings.Contains(out, "<opml") || !strings.Contains(out, srv.URL+"/b.xml") {
		t.Errorf("export: %s", out)
	}
	file := filepath.Join(t.TempDir(), "morning.opml")
	mine(t, db, "export", "Morning", file)

	// Import makes the feed if it's missing, and skips sources it has.
	if out := mine(t, db, "import", "Evening", file); out != "created feed \"Evening\"\nimported 2 sources into \"Evening\" (0 already present)\n" {
		t.Errorf("import: %q", out)
	}
	if out := mine(t, db, "import", "Evening", file); out != "imported 0 sources into \"Evening\" (2 already present)\n" {
		t.Errorf("import again: %q", out)
	}
	bad := filepath.Join(t.TempDir(), "bad.opml")
	os.WriteFile(bad, []byte("not xml"), 0o600)
	failsWith(t, db, "parse opml", "import", "Evening", bad)
}

func TestConfigCommands(t *testing.T) {
	db := newDB(t)
	srv := rss(t)
	mine(t, db, "feed", "add", "Morning")
	mine(t, db, "source", "add", "Morning", srv.URL+"/a.xml")

	// Export writes JSON, all of it or only the settings.
	var cfg struct {
		Feeds []struct{ Name string } `json:"feeds"`
	}
	if err := json.Unmarshal([]byte(mine(t, db, "config", "export")), &cfg); err != nil || len(cfg.Feeds) != 1 || cfg.Feeds[0].Name != "Morning" {
		t.Errorf("config export: %+v, %v", cfg, err)
	}
	cfg.Feeds = nil
	if err := json.Unmarshal([]byte(mine(t, db, "config", "export", "-settings")), &cfg); err != nil || len(cfg.Feeds) != 0 {
		t.Errorf("config export -settings: %+v, %v", cfg, err)
	}

	// Importing it into an account without the feed adds it.
	file := filepath.Join(t.TempDir(), "config.json")
	mine(t, db, "config", "export", file)
	mine(t, db, "feed", "rm", "Morning")
	if out := mine(t, db, "config", "import", file); !strings.HasPrefix(out, "imported: ") {
		t.Errorf("config import: %q", out)
	}
	if out := mine(t, db, "source", "list", "Morning"); !strings.Contains(out, srv.URL+"/a.xml") {
		t.Errorf("after config import: %s", out)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte("{"), 0o600)
	failsWith(t, db, "nothing imported", "config", "import", bad)
}

func TestLatest(t *testing.T) {
	db := newDB(t)
	mine(t, db, "feed", "add", "Morning")
	if out := mine(t, db, "latest", "Morning"); out != "no editions yet\n" {
		t.Errorf("latest of a new feed: %q", out)
	}
	failsWith(t, db, "not found", "latest", "Nope")
}

func TestUserCommands(t *testing.T) {
	db := newDB(t)
	mine(t, db, "feed", "add", "Morning")
	out, err := cli(t, db, "", "user", "list")
	if err != nil || !strings.Contains(out, me+"  1") {
		t.Errorf("user list: %q, %v", out, err)
	}
	if _, err := cli(t, db, "", "user", "2fa-off", me); err == nil || !strings.Contains(err.Error(), "doesn't have two-factor") {
		t.Errorf("2fa-off without it on: %v", err)
	}
	if out, err := cli(t, db, "", "user", "suspend", me); err != nil || !strings.HasPrefix(out, "suspended "+me) {
		t.Errorf("user suspend: %q, %v", out, err)
	}
	if out, _ := cli(t, db, "", "user", "suspend", me); out != me+" is already suspended\n" {
		t.Errorf("suspending again: %q", out)
	}
	if out, _ := cli(t, db, "", "user", "list"); !strings.Contains(out, "(suspended)") {
		t.Errorf("user list doesn't show it's suspended: %q", out)
	}
	if out, err := cli(t, db, "", "user", "resume", me); err != nil || !strings.HasPrefix(out, "resumed "+me) {
		t.Errorf("user resume: %q, %v", out, err)
	}
	if out, _ := cli(t, db, "", "user", "list"); strings.Contains(out, "(suspended)") {
		t.Errorf("user list still shows it's suspended: %q", out)
	}
	if _, err := cli(t, db, "", "user", "rm", "nobody@example.com"); err == nil || !strings.Contains(err.Error(), "no account") {
		t.Errorf("user rm of no account: %v", err)
	}

	// Deleting asks for the email again.
	if _, err := cli(t, db, "someone@else.com\n", "user", "rm", me); err == nil || !strings.Contains(err.Error(), "nothing was deleted") {
		t.Errorf("user rm, wrong email: %v", err)
	}
	if out, err := cli(t, db, strings.ToUpper(me)+"\n", "user", "rm", me); err != nil || out != "deleted "+me+"\n" {
		t.Errorf("user rm: %q, %v", out, err)
	}
	if out, _ := cli(t, db, "", "user", "list"); strings.Contains(out, me) {
		t.Errorf("user rm left it: %s", out)
	}
}

func TestAPICommands(t *testing.T) {
	db := newDB(t)
	token, err := cli(t, db, "", "api", "token", "add", "signup")
	if err != nil || len(strings.TrimSpace(token)) < 40 {
		t.Fatalf("api token add: %q, %v", token, err)
	}
	if _, err := cli(t, db, "", "api", "token", "add", "SignUp"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("adding the name again: %v", err)
	}
	if _, err := cli(t, db, "", "api", "token", "add", "two words"); err == nil || !strings.Contains(err.Error(), "spaces") {
		t.Errorf("a name with a space: %v", err)
	}
	if out, err := cli(t, db, "", "api", "token", "list"); err != nil || !strings.Contains(out, "signup") || strings.Contains(out, strings.TrimSpace(token)) {
		t.Errorf("api token list: %q, %v; want the name and not the token", out, err)
	}

	// The API needs somewhere to point links at, and a way to send them.
	t.Setenv("PAPERWAIT_URL", "")
	t.Setenv("PAPERWAIT_SMTP_HOST", "")
	if _, err := cli(t, db, "", "api", "serve"); err == nil || !strings.Contains(err.Error(), "PAPERWAIT_URL") {
		t.Errorf("api serve without them: %v", err)
	}
	t.Setenv("PAPERWAIT_URL", "paperwait.example.com")
	t.Setenv("PAPERWAIT_SMTP_HOST", "mail.example.com")
	if _, err := cli(t, db, "", "api", "serve"); err == nil || !strings.Contains(err.Error(), "such as https://") {
		t.Errorf("api serve with an address that isn't a URL: %v", err)
	}

	if _, err := cli(t, db, "", "api", "token", "rm", "nothing"); err == nil || !strings.Contains(err.Error(), "no API token") {
		t.Errorf("rm of no token: %v", err)
	}
	if _, err := cli(t, db, "wrong\n", "api", "token", "rm", "signup"); err == nil || !strings.Contains(err.Error(), "nothing was deleted") {
		t.Errorf("rm, wrong name: %v", err)
	}
	if out, err := cli(t, db, "SIGNUP\n", "api", "token", "rm", "signup"); err != nil || out != "deleted API token signup\n" {
		t.Errorf("api token rm: %q, %v", out, err)
	}
	if out, _ := cli(t, db, "", "api", "token", "list"); strings.Contains(out, "signup") {
		t.Errorf("rm left it: %q", out)
	}
}
