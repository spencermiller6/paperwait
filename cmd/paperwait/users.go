package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"

	"paperwait/internal/manage/login"
	"paperwait/internal/store"
)

// ---- user ----

func (a *app) userCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: paperwait user add|list|passwd|rm ...")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "add":
		if err := needArgs(args, 1, "user add EMAIL"); err != nil {
			return err
		}
		email, err := login.CheckEmail(args[0])
		if err != nil {
			return err
		}
		if _, _, err := a.root.FindAccount(ctx, email); err == nil {
			return fmt.Errorf("there's already an account %q", email)
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		hash, err := askPassword()
		if err != nil {
			return err
		}
		if _, err := a.root.AddAccount(ctx, email, hash); err != nil {
			return err
		}
		fmt.Printf("added %s\n", email)
		return nil

	case "list":
		if err := needArgs(args, 0, "user list"); err != nil {
			return err
		}
		accounts, err := a.root.ListAccounts(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "EMAIL\tFEEDS\tADDED")
		for _, acc := range accounts {
			feeds, err := a.root.As(acc.ID).ListFeeds(ctx)
			if err != nil {
				return err
			}
			note := ""
			if !acc.HasPassword {
				note = "  (no password: can't log in)"
			}
			fmt.Fprintf(tw, "%s\t%d\t%s%s\n", acc.Email, len(feeds), acc.CreatedAt.Format("2006-01-02"), note)
		}
		return tw.Flush()

	case "passwd":
		if err := needArgs(args, 1, "user passwd EMAIL"); err != nil {
			return err
		}
		acc, err := a.account(ctx, args[0])
		if err != nil {
			return err
		}
		hash, err := askPassword()
		if err != nil {
			return err
		}
		if err := a.root.SetPassword(ctx, acc.ID, hash, ""); err != nil {
			return err
		}
		fmt.Printf("password set for %s; its browsers are signed out\n", acc.Email)
		return nil

	case "rm":
		if err := needArgs(args, 1, "user rm EMAIL"); err != nil {
			return err
		}
		acc, err := a.account(ctx, args[0])
		if err != nil {
			return err
		}
		feeds, err := a.root.As(acc.ID).ListFeeds(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "This deletes %s with its %d feeds, filters, saved stories and settings. "+
			"It can't be undone.\nType the email again to delete it: ", acc.Email, len(feeds))
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return err
		}
		if !strings.EqualFold(strings.TrimSpace(line), acc.Email) {
			return errors.New("that isn't the email, so nothing was deleted")
		}
		// Deleting each feed through the builder also deletes its email
		// sources' addresses.
		p := a.pipeline()
		for _, f := range feeds {
			leftovers, err := p.DeleteFeed(ctx, f.ID)
			if err != nil {
				return err
			}
			for _, page := range leftovers {
				fmt.Printf("couldn't delete an email source's address; delete it at %s\n", page)
			}
		}
		if err := a.root.DeleteAccount(ctx, acc.ID); err != nil {
			return err
		}
		fmt.Printf("deleted %s\n", acc.Email)
		return nil
	}
	return fmt.Errorf("unknown user command %q", sub)
}

// account finds the account with the email.
func (a *app) account(ctx context.Context, email string) (store.Account, error) {
	acc, _, err := a.root.FindAccount(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		return acc, fmt.Errorf("there's no account %q (see paperwait user list)", email)
	}
	return acc, err
}

// askPassword asks for a new password twice, without echoing it, and
// returns its hash.
func askPassword() ([]byte, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, errors.New("this asks for the password, so run it in a terminal")
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		pw, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(pw), err
	}
	pw, err := ask("Password: ")
	if err != nil {
		return nil, err
	}
	if err := login.CheckPassword(pw); err != nil {
		return nil, err
	}
	again, err := ask("Again: ")
	if err != nil {
		return nil, err
	}
	if again != pw {
		return nil, errors.New("the passwords don't match")
	}
	return login.Hash(pw)
}
