package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"text/tabwriter"
	"time"

	"myfeed/internal/config"
	"myfeed/internal/opml"
	"myfeed/internal/schedule"
	"myfeed/internal/scheduler"
	"myfeed/internal/store"
	"myfeed/internal/web"
)

// parse is flag parsing that allows flags after positional arguments,
// so `feed add Morning -schedule "0 6 * * *"` works.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func needArgs(pos []string, n int, form string) error {
	if len(pos) != n {
		return fmt.Errorf("usage: myfeed %s", form)
	}
	return nil
}

// ---- feed ----

func (a *app) feedCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: myfeed feed add|set|list|rm ...")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "add":
		fs := flag.NewFlagSet("feed add", flag.ContinueOnError)
		sched := fs.String("schedule", schedule.Default, "cron schedule")
		tz := fs.String("tz", "UTC", "timezone the schedule runs in")
		pos, err := parse(fs, args)
		if err != nil {
			return err
		}
		if err := needArgs(pos, 1, "feed add NAME [-schedule CRON] [-tz ZONE]"); err != nil {
			return err
		}
		if err := scheduler.Validate(*sched, *tz); err != nil {
			return err
		}
		f, err := a.st.CreateFeed(ctx, pos[0], *sched, *tz)
		if err != nil {
			return err
		}
		fmt.Printf("created feed %q\n", f.Name)
		return nil

	case "set":
		fs := flag.NewFlagSet("feed set", flag.ContinueOnError)
		sched := fs.String("schedule", "", "cron schedule")
		tz := fs.String("tz", "", "timezone the schedule runs in")
		pos, err := parse(fs, args)
		if err != nil {
			return err
		}
		if err := needArgs(pos, 1, "feed set NAME [-schedule CRON] [-tz ZONE]"); err != nil {
			return err
		}
		f, err := a.st.GetFeed(ctx, pos[0])
		if err != nil {
			return err
		}
		fs.Visit(func(fl *flag.Flag) {
			switch fl.Name {
			case "schedule":
				f.Schedule = *sched
			case "tz":
				f.Timezone = *tz
			}
		})
		if err := scheduler.Validate(f.Schedule, f.Timezone); err != nil {
			return err
		}
		return a.st.UpdateFeed(ctx, f.ID, f.Name, f.Schedule, f.Timezone)

	case "list":
		feeds, err := a.st.ListFeeds(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSCHEDULE\tTIMEZONE\tSOURCES")
		for _, f := range feeds {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\n", f.Name, f.Schedule, f.Timezone, f.SourceCount)
		}
		return tw.Flush()

	case "rm":
		if err := needArgs(args, 1, "feed rm NAME"); err != nil {
			return err
		}
		f, err := a.st.GetFeed(ctx, args[0])
		if err != nil {
			return err
		}
		return a.st.DeleteFeed(ctx, f.ID)
	}
	return fmt.Errorf("unknown feed command %q", sub)
}

// ---- source ----

func (a *app) sourceCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: myfeed source add|rm|list|cp|mv ...")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "add":
		if err := needArgs(args, 2, "source add FEED URL"); err != nil {
			return err
		}
		f, err := a.st.GetFeed(ctx, args[0])
		if err != nil {
			return err
		}
		added, err := a.st.AddSource(ctx, f.ID, store.SourceFields{URL: args[1]})
		if err != nil {
			return err
		}
		if !added {
			fmt.Println("already in feed")
		}
		return nil

	case "rm":
		if err := needArgs(args, 2, "source rm FEED URL"); err != nil {
			return err
		}
		f, err := a.st.GetFeed(ctx, args[0])
		if err != nil {
			return err
		}
		return a.st.RemoveSource(ctx, f.ID, args[1])

	case "list":
		if err := needArgs(args, 1, "source list FEED"); err != nil {
			return err
		}
		f, err := a.st.GetFeed(ctx, args[0])
		if err != nil {
			return err
		}
		sources, err := a.st.ListSources(ctx, f.ID)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "TITLE\tSECTION\tURL\tLAST FETCH\tSTATUS")
		for _, s := range sources {
			last, status := "never", "ok"
			if !s.LastFetchedAt.IsZero() {
				last = s.LastFetchedAt.Local().Format("2006-01-02 15:04")
			}
			if s.LastError != "" {
				status = "error: " + s.LastError
			} else if s.LastFetchedAt.IsZero() {
				status = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.DisplayName(), s.SectionName(), s.URL, last, status)
		}
		return tw.Flush()

	case "cp", "mv":
		if len(args) < 2 {
			return fmt.Errorf("usage: myfeed source %s FEED OTHER [URL...]", sub)
		}
		from, err := a.st.GetFeed(ctx, args[0])
		if err != nil {
			return err
		}
		to, err := a.st.GetFeed(ctx, args[1])
		if err != nil {
			return err
		}
		sources, err := a.st.ListSources(ctx, from.ID)
		if err != nil {
			return err
		}
		var ids []int64
		for _, u := range args[2:] {
			i := slices.IndexFunc(sources, func(s store.Source) bool { return s.URL == u })
			if i < 0 {
				return fmt.Errorf("source %q: %w", u, store.ErrNotFound)
			}
			ids = append(ids, sources[i].ID)
		}
		transfer, done := a.st.CopySources, "copied"
		if sub == "mv" {
			transfer, done = a.st.MoveSources, "moved"
		}
		res, err := transfer(ctx, from.ID, to.ID, ids)
		if err != nil {
			return err
		}
		fmt.Printf("%s %d to %s\n", done, res.Done, to.Name)
		for _, s := range res.Skipped {
			fmt.Printf("skipped %s: already in %s\n", s.URL, to.Name)
		}
		return nil
	}
	return fmt.Errorf("unknown source command %q", sub)
}

// ---- import ----

func (a *app) importCmd(ctx context.Context, args []string) error {
	if err := needArgs(args, 2, "import FEED FILE.opml"); err != nil {
		return err
	}
	file, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer file.Close()
	root, err := opml.Parse(file)
	if err != nil {
		return err
	}

	f, err := a.st.GetFeed(ctx, args[0])
	if errors.Is(err, store.ErrNotFound) {
		if f, err = a.st.CreateFeed(ctx, args[0], schedule.Default, "UTC"); err != nil {
			return err
		}
		fmt.Printf("created feed %q\n", f.Name)
	} else if err != nil {
		return err
	}

	added, err := opml.Import(ctx, a.st, f, root)
	if err != nil {
		return err
	}
	fmt.Printf("imported %d sources into %q (%d already present)\n", added, f.Name, root.Body.Count()-added)
	return nil
}

func (a *app) exportCmd(ctx context.Context, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: myfeed export FEED [FILE.opml]")
	}
	f, err := a.st.GetFeed(ctx, args[0])
	if err != nil {
		return err
	}
	sources, err := a.st.ListSources(ctx, f.ID)
	if err != nil {
		return err
	}
	sections, err := a.st.ListSections(ctx, f.ID)
	if err != nil {
		return err
	}
	fields, err := a.st.ListFields(ctx)
	if err != nil {
		return err
	}
	out := os.Stdout
	if len(args) == 2 {
		if out, err = os.Create(args[1]); err != nil {
			return err
		}
		defer out.Close()
	}
	if err := opml.Write(out, opml.FromFeed(f, store.BuildOutline(sections, sources), fields), time.Now()); err != nil {
		return err
	}
	if out != os.Stdout {
		fmt.Fprintf(os.Stderr, "wrote %d sources to %s\n", len(sources), args[1])
		return out.Close()
	}
	return nil
}

// ---- configuration ----

func (a *app) configCmd(ctx context.Context, args []string) error {
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "export":
		settingsOnly := len(args) > 0 && args[0] == "-settings"
		if settingsOnly {
			args = args[1:]
		}
		if len(args) > 1 {
			return errors.New("usage: myfeed config export [-settings] [FILE.json]")
		}
		cfg, err := config.Export(ctx, a.st)
		if err != nil {
			return err
		}
		if settingsOnly {
			cfg = cfg.SettingsOnly()
		}
		if len(args) == 0 {
			return config.Write(os.Stdout, cfg)
		}
		out, err := os.Create(args[0])
		if err != nil {
			return err
		}
		defer out.Close()
		if err := config.Write(out, cfg); err != nil {
			return err
		}
		if settingsOnly {
			fmt.Fprintf(os.Stderr, "wrote settings, without feeds, to %s\n", args[0])
		} else {
			fmt.Fprintf(os.Stderr, "wrote %d feeds to %s\n", len(cfg.Feeds), args[0])
		}
		return out.Close()

	case "import":
		if err := needArgs(args, 1, "config import FILE.json"); err != nil {
			return err
		}
		file, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer file.Close()
		cfg, err := config.Read(file)
		if err != nil {
			return fmt.Errorf("nothing imported: %w", err)
		}
		res, err := config.Import(ctx, a.st, cfg)
		if err != nil {
			return err
		}
		fmt.Printf("imported: %s\n", res)
		return nil
	}
	return errors.New("usage: myfeed config export [-settings] [FILE.json] | config import FILE.json")
}

// ---- fetch / build / run ----

func (a *app) fetchCmd(ctx context.Context, args []string) error {
	var (
		sources []store.Source
		err     error
	)
	switch len(args) {
	case 0:
		sources, err = a.st.ListAllSources(ctx)
	case 1:
		var f store.Feed
		if f, err = a.st.GetFeed(ctx, args[0]); err == nil {
			sources, err = a.st.ListSources(ctx, f.ID)
		}
	default:
		return errors.New("usage: myfeed fetch [FEED]")
	}
	if err != nil {
		return err
	}
	stats, err := a.pipeline(a.outDir).Refresh(ctx, sources)
	if err != nil {
		return err
	}
	fmt.Printf("fetched %d sources (%d failed), %d new items\n", stats.Sources, stats.Failed, stats.NewItems)
	return nil
}

func (a *app) buildCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	out := fs.String("out", a.outDir, "directory to write digests to")
	open := fs.Bool("open", false, "open the result in the default browser")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := needArgs(pos, 1, "build FEED [-out DIR] [-open]"); err != nil {
		return err
	}
	feed, err := a.st.GetFeed(ctx, pos[0])
	if err != nil {
		return err
	}
	// The latest edition: of the most recent block that has ended with
	// stories, made now if it hasn't been.
	p := a.pipeline(*out)
	if err := p.RefreshFeed(ctx, feed); err != nil {
		return err
	}
	end, ok, err := p.LatestBlock(ctx, feed, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		fmt.Println("no editions yet")
		return nil
	}
	res, err := p.BuildBlock(ctx, feed, end)
	if err != nil {
		return err
	}
	if res.Items == 0 {
		fmt.Println("nothing to show in the latest edition")
		return nil
	}
	fmt.Printf("%d stories in %s\n", res.Items, res.Destination)
	if *open {
		return exec.Command("xdg-open", res.Destination).Start()
	}
	return nil
}

func (a *app) runCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	out := fs.String("out", a.outDir, "directory to write digests to")
	addr := fs.String("addr", "localhost:8080", `address for the web UI ("" disables it)`)
	if _, err := parse(fs, args); err != nil {
		return err
	}

	// If either the scheduler or the web server stops, stop the other too.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 2)
	running := 1

	p := a.pipeline(*out)
	s := &scheduler.Scheduler{Store: a.st, Pipeline: p, Log: a.log}
	a.log.Info("scheduler started", "out", *out, "time", time.Now().Format(time.RFC1123))
	go func() { errc <- s.Run(ctx) }()
	if *addr != "" {
		w := &web.Server{Store: a.st, Pipeline: p, Log: a.log}
		go func() { errc <- w.ListenAndServe(ctx, *addr) }()
		running++
	}

	err := <-errc
	cancel()
	for range running - 1 {
		if e := <-errc; err == nil {
			err = e
		}
	}
	return err
}
