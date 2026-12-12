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

	"paperwait/internal/manage/accounts"
	"paperwait/internal/manage/login"
	"paperwait/internal/store"
)

// ---- user ----

func (a *app) userCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: paperwait user add|list|passwd|2fa-off|suspend|resume|rm ...")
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
		pw, err := askPassword()
		if err != nil {
			return err
		}
		if _, err := accounts.Add(ctx, a.root, email, pw); err != nil {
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
			if acc.TwoFactor {
				note = "  (two-factor login)"
			}
			if !acc.HasPassword {
				note = "  (no password: can't log in)"
			}
			if acc.Suspended {
				note += "  (suspended)"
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
		pw, err := askPassword()
		if err != nil {
			return err
		}
		if err := accounts.SetPassword(ctx, a.root, acc.ID, pw); err != nil {
			return err
		}
		fmt.Printf("password set for %s; its browsers are signed out\n", acc.Email)
		return nil

	case "2fa-off":
		if err := needArgs(args, 1, "user 2fa-off EMAIL"); err != nil {
			return err
		}
		acc, err := a.account(ctx, args[0])
		if err != nil {
			return err
		}
		if !acc.TwoFactor {
			return fmt.Errorf("%s doesn't have two-factor login on", acc.Email)
		}
		if err := accounts.TurnOffTwoFactor(ctx, a.root, acc.ID); err != nil {
			return err
		}
		fmt.Printf("two-factor login is off for %s; it logs in with its password alone\n", acc.Email)
		return nil

	case "suspend", "resume":
		if err := needArgs(args, 1, "user "+sub+" EMAIL"); err != nil {
			return err
		}
		acc, err := a.account(ctx, args[0])
		if err != nil {
			return err
		}
		if sub == "suspend" {
			if acc.Suspended {
				fmt.Printf("%s is already suspended\n", acc.Email)
				return nil
			}
			if err := accounts.Suspend(ctx, a.root, acc.ID); err != nil {
				return err
			}
			fmt.Printf("suspended %s: its feeds aren't fetched, and logging in shows only its backups\n", acc.Email)
			return nil
		}
		if !acc.Suspended {
			fmt.Printf("%s isn't suspended\n", acc.Email)
			return nil
		}
		if err := accounts.Resume(ctx, a.root, acc.ID); err != nil {
			return err
		}
		fmt.Printf("resumed %s: its feeds pick up at their next block\n", acc.Email)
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
			"It can't be undone.\n", acc.Email, len(feeds))
		if !confirm("Type the email again to delete it: ", acc.Email) {
			return errors.New("that isn't the email, so nothing was deleted")
		}
		leftovers, err := accounts.Delete(ctx, a.root, a.pipeline(), acc.ID)
		for _, page := range leftovers {
			fmt.Printf("couldn't delete an email source's address; delete it at %s\n", page)
		}
		if err != nil {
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

// confirm asks for want to be typed again, ignoring case, and reports
// whether it was.
func confirm(prompt, want string) bool {
	fmt.Fprint(os.Stderr, prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), want)
}

// askPassword asks for a new password twice, without echoing it, and
// returns it, checked.
func askPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("this asks for the password, so run it in a terminal")
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		pw, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(pw), err
	}
	pw, err := ask("Password: ")
	if err != nil {
		return "", err
	}
	if err := login.CheckPassword(pw); err != nil {
		return "", err
	}
	again, err := ask("Again: ")
	if err != nil {
		return "", err
	}
	if again != pw {
		return "", errors.New("the passwords don't match")
	}
	return pw, nil
}
