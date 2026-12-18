package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"paperwait/internal/builder"
	"paperwait/internal/manage/config"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/web"
)

func needArgs(pos []string, n int, form string) error {
	if len(pos) != n {
		return fmt.Errorf("usage: paperwait %s", form)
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
			return errors.New("usage: paperwait config export [-settings] [FILE.json]")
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
		before, err := a.st.ListAllSources(ctx)
		if err != nil {
			return err
		}
		res, err := config.Import(ctx, a.st, cfg)
		if err != nil {
			return err
		}
		if _, err := a.pipeline().FetchAdded(ctx, a.st, before); err != nil {
			return err
		}
		fmt.Printf("imported: %s\n", res)
		if warning := cfg.Warning(); warning != "" {
			fmt.Fprintln(os.Stderr, "warning: "+warning)
		}
		return nil
	}
	return errors.New("usage: paperwait config export [-settings] [FILE.json] | config import FILE.json")
}

// ---- backup ----

func (a *app) backupCmd(ctx context.Context, args []string) error {
	if err := needArgs(args, 1, "backup FILE"); err != nil {
		return err
	}
	if err := a.root.Backup(ctx, args[0]); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "wrote a copy of the database to %s\n", args[0])
	return nil
}

// ---- run ----

func (a *app) runCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	addr := fs.String("addr", "localhost:8080", `address for the web UI ("" disables it)`)
	if err := fs.Parse(args); err != nil {
		return err
	}

	// If either the scheduler or the web server stops, stop the other too.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 3)
	running := 1

	p := a.pipeline()
	d := &deliver.Deliverer{Store: a.root, Modes: map[string]deliver.Mode{}, Log: a.log}
	if mail, ok := smtp(); ok {
		d.Modes[deliver.Email] = &deliver.EmailMode{SMTP: mail}
		d.Mail = mail
	}
	links, err := a.links()
	if err != nil {
		return err
	}
	s := &builder.Scheduler{Store: a.root, Builder: p, Log: a.log, Announce: d.Block}
	a.log.Info("scheduler started", "time", time.Now().Format(time.RFC1123))
	go func() { errc <- s.Run(ctx) }()
	if *addr != "" {
		h := web.Handler(a.root, p, d, links, a.log)
		go func() { errc <- site.Serve(ctx, *addr, h, a.log) }()
		running++
	}

	err = <-errc
	cancel()
	for range running - 1 {
		if e := <-errc; err == nil {
			err = e
		}
	}
	return err
}
