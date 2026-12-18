package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"paperwait/internal/builder/schedule"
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

// mine runs a command on me's account, failing the test if it fails.
func mine(t *testing.T, db string, args ...string) string {
	t.Helper()
	out, err := cli(t, db, "", append([]string{"-user", me}, args...)...)
	if err != nil {
		t.Fatalf("paperwait %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// failsWith runs a command on me's account, which should fail with want in
// the error.
func failsWith(t *testing.T, db, want string, args ...string) {
	t.Helper()
	_, err := cli(t, db, "", append([]string{"-user", me}, args...)...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("paperwait %s: %v, want %q", strings.Join(args, " "), err, want)
	}
}

// myStore opens me's part of the database at db, until the test ends.
func myStore(t *testing.T, db string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	account, _, err := st.FindAccount(context.Background(), me)
	if err != nil {
		t.Fatal(err)
	}
	return st.As(account.ID)
}

// addFeed gives me a feed with the sources at urls.
func addFeed(t *testing.T, st *store.Store, name string, urls ...string) store.Feed {
	t.Helper()
	f, err := st.CreateFeed(context.Background(), name, schedule.Default)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range urls {
		if _, err := st.AddSource(context.Background(), f.ID, store.SourceFields{URL: u}); err != nil {
			t.Fatal(err)
		}
	}
	return f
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
	if _, err := cli(t, db, "", "config", "export"); err == nil || !strings.Contains(err.Error(), "-user EMAIL") {
		t.Errorf("config export without -user: %v", err)
	}
	if _, err := cli(t, db, "", "-user", "nobody@example.com", "config", "export"); err == nil || !strings.Contains(err.Error(), "no account") {
		t.Errorf("config export for no account: %v", err)
	}
	if _, err := cli(t, db, "", "-user", me, "user", "list"); err == nil || !strings.Contains(err.Error(), "doesn't take -user") {
		t.Errorf("user list with -user: %v", err)
	}
	if _, err := cli(t, db, "", "nope"); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("unknown command: %v", err)
	}
}

func TestConfigCommands(t *testing.T) {
	db := newDB(t)
	ctx, st, url := context.Background(), myStore(t, db), rss(t).URL+"/a.xml"
	f := addFeed(t, st, "Morning", url)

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

	// Importing it into an account without the feed adds it, and fetches it.
	file := filepath.Join(t.TempDir(), "config.json")
	mine(t, db, "config", "export", file)
	if err := st.DeleteFeed(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if out := mine(t, db, "config", "import", file); !strings.HasPrefix(out, "imported: ") {
		t.Errorf("config import: %q", out)
	}
	if srcs, err := st.ListAllSources(ctx); err != nil || len(srcs) != 1 || srcs[0].URL != url || srcs[0].LastFetchedAt.IsZero() {
		t.Errorf("after config import: %+v, %v", srcs, err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte("{"), 0o600)
	failsWith(t, db, "nothing imported", "config", "import", bad)
}

func TestUserCommands(t *testing.T) {
	db := newDB(t)
	addFeed(t, myStore(t, db), "Morning")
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

func TestBackup(t *testing.T) {
	db := newDB(t)
	addFeed(t, myStore(t, db), "Morning") // and keeps the database open, as a running Paperwait would

	file := filepath.Join(t.TempDir(), "copy.db")
	if _, err := cli(t, db, "", "backup", file); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the copy's permissions: %v, %v", info.Mode(), err)
	}
	if feeds, err := myStore(t, file).ListFeeds(context.Background()); err != nil || len(feeds) != 1 || feeds[0].Name != "Morning" {
		t.Errorf("the copy's feeds: %+v, %v", feeds, err)
	}

	if _, err := cli(t, db, "", "backup", file); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("backup over a file: %v", err)
	}
	failsWith(t, db, "doesn't take -user", "backup", filepath.Join(t.TempDir(), "mine.db"))
}

func TestVersion(t *testing.T) {
	db := filepath.Join(t.TempDir(), "none.db")
	out, err := cli(t, db, "", "version")
	if err != nil || !strings.HasPrefix(out, "paperwait ") || !strings.Contains(out, fmt.Sprintf("(database version %d)", store.SchemaVersion())) {
		t.Errorf("version: %q, %v", out, err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("version opened the database: %v", err)
	}
}
