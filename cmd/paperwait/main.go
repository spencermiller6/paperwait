// Command paperwait curates RSS feeds into scheduled newspaper-style digests.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	_ "time/tzdata" // every zone the UI offers works even without system tzdata

	"paperwait/internal/builder"
	"paperwait/internal/builder/fetch"
	"paperwait/internal/store"
)

const usageText = `Paperwait - curated RSS digests on a schedule

Usage: paperwait [-db PATH] [-user EMAIL] COMMAND [ARGS]

Accounts:
  user add EMAIL                                add an account, asking for its password
  user list
  user passwd EMAIL                             set an account's password, signing out its
                                                browsers
  user 2fa-off EMAIL                            turn off an account's two-factor login, such as
                                                after its owner loses their phone
  user suspend EMAIL                            stop fetching an account's feeds; logging in to it
                                                shows only that it's suspended, and its backups
  user resume EMAIL                             undo suspend; its feeds pick up at their next block
  user rm EMAIL                                 delete an account and everything it has,
                                                after typing its email again

Admins, who manage accounts on the admin site (they aren't accounts):
  admin add NAME                                add an admin, asking for its password and
                                                setting up its two-factor login
  admin list
  admin passwd NAME                             set an admin's password, signing it out
  admin 2fa NAME                                give an admin a new two-factor secret, such as
                                                after losing their phone, signing it out
  admin codes NAME                              give an admin new backup codes, each good once
                                                in place of a code from the app
  admin rm NAME
  admin serve [-addr localhost:8090]            serve the admin site, where admins add, change
                                                and delete accounts; logging in takes the name,
                                                password and a code, and lasts 15 minutes

API tokens, which let a program (such as a hosted sign-up) manage accounts through the admin API:
  api token add NAME                            add a token, printing it once
  api token list
  api token rm NAME
  api serve [-addr localhost:8091]              serve the admin API, which adds, looks up, suspends,
                                                resumes and deletes accounts; adding one emails
                                                it a link to set its password, so it needs
                                                $PAPERWAIT_URL and SMTP

Backups of one account's settings and feeds, named with -user, such as
"paperwait -user you@example.com config export":
  config export [-settings] [FILE.json]         write settings, feeds, sections and sources
                                                as JSON (default: stdout); -settings leaves
                                                out the feeds
  config import FILE.json                       add and update from such a file (never deletes)

A copy of the whole database, every account and everything it has:
  backup FILE                                   write it to FILE, which mustn't exist yet, while
                                                Paperwait keeps running; only you can read it

Running:
  run [-addr localhost:8080]                    fetch every account's feeds as their blocks
                                                end and serve the web UI ("-addr ''" turns
                                                it off); logging in to it needs an account
  version                                       print this build's version and the database
                                                version it knows

Feeds, sources and everything else are managed in the web UI.
Email goes to the address under each account's Settings in the web UI, through the SMTP server in
$PAPERWAIT_SMTP_HOST, $PAPERWAIT_SMTP_PORT (587), $PAPERWAIT_SMTP_USER, $PAPERWAIT_SMTP_PASS and
$PAPERWAIT_SMTP_FROM (the user, unless set).
With SMTP and $PAPERWAIT_URL, the web UI's public address (such as https://paperwait.example.com),
the login page offers Forgot password, which emails a link to set a new one, and adding an account
on the admin site emails it a link to set its password, instead of asking you for one.
Find feed also asks the RSSHub server at $PAPERWAIT_RSSHUB, if set, for feeds of sites without good ones.
Email sources are made at the Kill the Newsletter server at $PAPERWAIT_KTN, if set,
such as https://kill-the-newsletter.com.
Data lives in $XDG_DATA_HOME/paperwait (override the database with -db or $PAPERWAIT_DB).
`

func usage() { fmt.Fprint(os.Stderr, usageText) }

// version is this build's version, which Go takes from the git tag it was
// built at, such as v1.0.0, or from the commit after it.
func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "development build"
}

// started logs that a service is starting, and which version it is.
func (a *app) started(what string, args ...any) {
	a.log.Info(what+" started", append([]any{"version", version()}, args...)...)
}

type app struct {
	root *store.Store // every account's data
	st   *store.Store // the -user account's
	log  *slog.Logger
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("paperwait", flag.ContinueOnError)
	fs.Usage = usage
	dbPath := fs.String("db", envOr("PAPERWAIT_DB", filepath.Join(dataDir(), "paperwait.db")), "path to the SQLite database")
	user := fs.String("user", "", "the email of the account to work on")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 || rest[0] == "help" {
		usage()
		return nil
	}
	if rest[0] == "version" { // before opening the database, which would update it
		fmt.Printf("paperwait %s (database version %d)\n", version(), store.SchemaVersion())
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	a := &app{root: st, log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	if copied := st.UpdateCopy(); copied != "" {
		a.log.Info("copied the database before updating it", "copy", copied)
	}

	cmd, cmdArgs := rest[0], rest[1:]
	switch cmd {
	case "user", "admin", "api", "backup", "run":
		if *user != "" {
			return fmt.Errorf("%s works on every account, so it doesn't take -user", cmd)
		}
	case "config":
		if *user == "" {
			return fmt.Errorf("%s works on one account: say which with -user EMAIL (see paperwait user list)", cmd)
		}
		account, _, err := st.FindAccount(ctx, *user)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("there's no account %q (see paperwait user list)", *user)
		} else if err != nil {
			return err
		}
		a.st = st.As(account.ID)
	}
	switch cmd {
	case "user":
		return a.userCmd(ctx, cmdArgs)
	case "admin":
		return a.adminCmd(ctx, cmdArgs)
	case "api":
		return a.apiCmd(ctx, cmdArgs)
	case "config":
		return a.configCmd(ctx, cmdArgs)
	case "backup":
		return a.backupCmd(ctx, cmdArgs)
	case "run":
		return a.runCmd(ctx, cmdArgs)
	default:
		usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func (a *app) pipeline() *builder.Builder {
	rsshub, ktn := os.Getenv("PAPERWAIT_RSSHUB"), os.Getenv("PAPERWAIT_KTN")
	return &builder.Builder{Store: a.root, Fetcher: fetch.New(rsshub, ktn), Log: a.log, RSSHub: rsshub, KTN: ktn}
}

func dataDir() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "paperwait")
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
