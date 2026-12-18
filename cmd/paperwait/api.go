package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"paperwait/internal/manage/api"
	"paperwait/internal/manage/login"
	"paperwait/internal/reader/deliver"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// ---- api ----

func (a *app) apiCmd(ctx context.Context, args []string) error {
	const usage = "usage: paperwait api token add|list|rm ... | api serve [-addr ADDR]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "token":
		return a.apiTokenCmd(ctx, args)

	case "serve":
		fs := flag.NewFlagSet("api serve", flag.ContinueOnError)
		addr := fs.String("addr", "localhost:8091", "address for the admin API")
		if err := fs.Parse(args); err != nil {
			return err
		}
		links, err := a.links()
		if err != nil {
			return err
		}
		if links == nil {
			return errors.New("the admin API emails new accounts a link to set their password, " +
				"so it needs $PAPERWAIT_URL and $PAPERWAIT_SMTP_HOST (see paperwait help)")
		}
		tokens, err := a.root.ListAPITokens(ctx)
		if err != nil {
			return err
		}
		if len(tokens) == 0 {
			a.log.Warn("there are no API tokens, so nothing can use the API; add one with paperwait api token add NAME")
		}
		a.started("admin API")
		return site.Serve(ctx, *addr, api.Handler(a.root, a.pipeline(), links, a.log), a.log)
	}
	return errors.New(usage)
}

func (a *app) apiTokenCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: paperwait api token add|list|rm ...")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "add":
		if err := needArgs(args, 1, "api token add NAME"); err != nil {
			return err
		}
		name := args[0]
		if err := login.CheckName("an API token", name); err != nil {
			return err
		}
		token := login.NewToken()
		_, err := a.root.AddAPIToken(ctx, name, login.TokenHash(token))
		if errors.Is(err, store.ErrExists) {
			return fmt.Errorf("there's already an API token %q", name)
		} else if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Added API token %s. Here it is; it isn't shown again, so keep it now:\n", name)
		fmt.Println(token)
		return nil

	case "list":
		if err := needArgs(args, 0, "api token list"); err != nil {
			return err
		}
		tokens, err := a.root.ListAPITokens(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tADDED")
		for _, t := range tokens {
			fmt.Fprintf(tw, "%s\t%s\n", t.Name, t.CreatedAt.Format("2006-01-02"))
		}
		return tw.Flush()

	case "rm":
		if err := needArgs(args, 1, "api token rm NAME"); err != nil {
			return err
		}
		tokens, err := a.root.ListAPITokens(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(tokens, func(t store.APIToken) bool { return strings.EqualFold(t.Name, args[0]) })
		if i < 0 {
			return fmt.Errorf("there's no API token %q (see paperwait api token list)", args[0])
		}
		name := tokens[i].Name
		if !confirm(fmt.Sprintf("This deletes API token %s, so what uses it can't any more. Type its name again to delete it: ", name), name) {
			return errors.New("that isn't the name, so nothing was deleted")
		}
		if err := a.root.DeleteAPIToken(ctx, name); err != nil {
			return err
		}
		fmt.Printf("deleted API token %s\n", name)
		return nil
	}
	return fmt.Errorf("unknown api token command %q", sub)
}

// smtp is the mail server in the environment, if one is set.
func smtp() (deliver.SMTP, bool) {
	host := os.Getenv("PAPERWAIT_SMTP_HOST")
	return deliver.SMTP{
		Host:     host,
		Port:     os.Getenv("PAPERWAIT_SMTP_PORT"),
		Username: os.Getenv("PAPERWAIT_SMTP_USER"),
		Password: os.Getenv("PAPERWAIT_SMTP_PASS"),
		From:     os.Getenv("PAPERWAIT_SMTP_FROM"),
	}, host != ""
}

// links emails password links, pointing at $PAPERWAIT_URL through the mail
// server; nil if either isn't set.
func (a *app) links() (*login.Links, error) {
	base := os.Getenv("PAPERWAIT_URL")
	mail, ok := smtp()
	if base == "" || !ok {
		return nil, nil
	}
	if u, err := url.Parse(base); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("$PAPERWAIT_URL is %q; it should be the web UI's address, such as https://paperwait.example.com", base)
	}
	return &login.Links{Mail: mail, URL: base}, nil
}
