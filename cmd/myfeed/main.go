// Command myfeed curates RSS feeds into scheduled newspaper-style digests.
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
	"syscall"
	_ "time/tzdata" // every zone the UI offers works even without system tzdata

	"myfeed/internal/builder"
	"myfeed/internal/builder/fetch"
	"myfeed/internal/store"
)

const usageText = `myfeed - curated RSS digests on a schedule

Usage: myfeed [-db PATH] [-user EMAIL] COMMAND [ARGS]

Accounts:
  user add EMAIL                                add an account, asking for its password
  user list
  user passwd EMAIL                             set an account's password, signing out its
                                                browsers
  user rm EMAIL                                 delete an account and everything it has,
                                                after typing its email again

Every command below works on one account's feeds and settings, so it needs
-user EMAIL, such as "myfeed -user you@example.com feed list".

Feeds:
  feed add NAME [-schedule CRON] [-tz ZONE]     schedule defaults to "0 6 * * *" (daily at 06:00)
  feed set NAME [-schedule CRON] [-tz ZONE] [-deliver web|email]
                                                email sends each edition as its block ends
  feed list
  feed rm NAME

Sources:
  source add FEED URL
  source rm FEED URL
  source list FEED
  source cp FEED OTHER [URL...]                 copy sources (default: all) to feed OTHER,
                                                skipping ones it already has
  source mv FEED OTHER [URL...]                 likewise, but take them out of FEED
  import FEED FILE.opml                         (creates FEED if missing)
  export FEED [FILE.opml]                       write FEED's sources as OPML (default: stdout)

Configuration:
  config export [-settings] [FILE.json]         write settings, feeds, sections and sources
                                                as JSON (default: stdout); -settings leaves
                                                out the feeds
  config import FILE.json                       add and update from such a file (never deletes)

Running:
  latest FEED [-addr ADDR] [-open]              print (or open) the address of FEED's latest edition
  run [-addr localhost:8080]                    fetch every account's feeds as their blocks
                                                end and serve the web UI ("-addr ''" turns
                                                it off); logging in to it needs an account

Schedules are standard 5-field cron expressions, evaluated in the feed's timezone.
Email goes to the address under each account's Settings in the web UI, through the SMTP server in
$MYFEED_SMTP_HOST, $MYFEED_SMTP_PORT (587), $MYFEED_SMTP_USER, $MYFEED_SMTP_PASS and
$MYFEED_SMTP_FROM (the user, unless set).
Find feed also asks the RSSHub server at $MYFEED_RSSHUB, if set, for feeds of sites without good ones.
Email sources are made at the Kill the Newsletter server at $MYFEED_KTN, if set,
such as https://kill-the-newsletter.com.
Data lives in $XDG_DATA_HOME/myfeed (override the database with -db or $MYFEED_DB).
`

func usage() { fmt.Fprint(os.Stderr, usageText) }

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
	fs := flag.NewFlagSet("myfeed", flag.ContinueOnError)
	fs.Usage = usage
	dbPath := fs.String("db", envOr("MYFEED_DB", filepath.Join(dataDir(), "myfeed.db")), "path to the SQLite database")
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	a := &app{root: st, log: slog.New(slog.NewTextHandler(os.Stderr, nil))}

	cmd, cmdArgs := rest[0], rest[1:]
	switch cmd {
	case "user", "run":
		if *user != "" {
			return fmt.Errorf("%s works on every account, so it doesn't take -user", cmd)
		}
	case "feed", "source", "import", "export", "config", "latest":
		if *user == "" {
			return fmt.Errorf("%s works on one account's feeds: say which with -user EMAIL (see myfeed user list)", cmd)
		}
		account, _, err := st.FindAccount(ctx, *user)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("there's no account %q (see myfeed user list)", *user)
		} else if err != nil {
			return err
		}
		a.st = st.As(account.ID)
	}
	switch cmd {
	case "user":
		return a.userCmd(ctx, cmdArgs)
	case "feed":
		return a.feedCmd(ctx, cmdArgs)
	case "source":
		return a.sourceCmd(ctx, cmdArgs)
	case "import":
		return a.importCmd(ctx, cmdArgs)
	case "export":
		return a.exportCmd(ctx, cmdArgs)
	case "config":
		return a.configCmd(ctx, cmdArgs)
	case "latest":
		return a.latestCmd(ctx, cmdArgs)
	case "run":
		return a.runCmd(ctx, cmdArgs)
	default:
		usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func (a *app) pipeline() *builder.Builder {
	return &builder.Builder{Store: a.root, Fetcher: fetch.New(), Log: a.log, RSSHub: os.Getenv("MYFEED_RSSHUB"),
		KTN: os.Getenv("MYFEED_KTN")}
}

func dataDir() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "myfeed")
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
