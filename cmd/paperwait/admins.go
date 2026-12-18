package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"paperwait/internal/manage/admin"
	"paperwait/internal/manage/login"
	"paperwait/internal/manage/twofactor"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// ---- admin ----

func (a *app) adminCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: paperwait admin add|list|passwd|2fa|codes|rm|serve ...")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "add":
		if err := needArgs(args, 1, "admin add NAME"); err != nil {
			return err
		}
		name := args[0]
		if err := admin.CheckName(name); err != nil {
			return err
		}
		if _, _, _, _, err := a.root.FindAdmin(ctx, name); err == nil {
			return fmt.Errorf("there's already an admin %q", name)
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		pw, err := askPassword()
		if err != nil {
			return err
		}
		hash, err := login.Hash(pw)
		if err != nil {
			return err
		}
		secret, step, err := enroll(name)
		if err != nil {
			return err
		}
		codes, hashes := twofactor.NewBackupCodes()
		if _, err := a.root.AddAdmin(ctx, name, hash, secret, step, hashes); err != nil {
			return err
		}
		fmt.Printf("added admin %s\n", name)
		printBackupCodes(codes)
		return nil

	case "list":
		if err := needArgs(args, 0, "admin list"); err != nil {
			return err
		}
		admins, err := a.root.ListAdmins(ctx)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tADDED\tBACKUP CODES LEFT")
		for _, ad := range admins {
			left, err := a.root.AdminBackupCodesLeft(ctx, ad.ID)
			if err != nil {
				return err
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\n", ad.Name, ad.CreatedAt.Format("2006-01-02"), left)
		}
		return tw.Flush()

	case "passwd":
		if err := needArgs(args, 1, "admin passwd NAME"); err != nil {
			return err
		}
		ad, err := a.admin(ctx, args[0])
		if err != nil {
			return err
		}
		pw, err := askPassword()
		if err != nil {
			return err
		}
		hash, err := login.Hash(pw)
		if err != nil {
			return err
		}
		if err := a.root.SetAdminPassword(ctx, ad.ID, hash); err != nil {
			return err
		}
		fmt.Printf("password set for admin %s; it's signed out\n", ad.Name)
		return nil

	case "2fa":
		if err := needArgs(args, 1, "admin 2fa NAME"); err != nil {
			return err
		}
		ad, err := a.admin(ctx, args[0])
		if err != nil {
			return err
		}
		secret, step, err := enroll(ad.Name)
		if err != nil {
			return err
		}
		codes, hashes := twofactor.NewBackupCodes()
		if err := a.root.SetAdminTOTPSecret(ctx, ad.ID, secret, step, hashes); err != nil {
			return err
		}
		fmt.Printf("admin %s has a new two-factor secret; codes from the old one and its old backup codes no "+
			"longer work, and it's signed out\n", ad.Name)
		printBackupCodes(codes)
		return nil

	case "codes":
		if err := needArgs(args, 1, "admin codes NAME"); err != nil {
			return err
		}
		ad, err := a.admin(ctx, args[0])
		if err != nil {
			return err
		}
		codes, hashes := twofactor.NewBackupCodes()
		if err := a.root.SetAdminBackupCodes(ctx, ad.ID, hashes); err != nil {
			return err
		}
		fmt.Printf("admin %s has new backup codes; the old ones no longer work\n", ad.Name)
		printBackupCodes(codes)
		return nil

	case "rm":
		if err := needArgs(args, 1, "admin rm NAME"); err != nil {
			return err
		}
		ad, err := a.admin(ctx, args[0])
		if err != nil {
			return err
		}
		if !confirm(fmt.Sprintf("This deletes admin %s. Type its name again to delete it: ", ad.Name), ad.Name) {
			return errors.New("that isn't the name, so nothing was deleted")
		}
		if err := a.root.DeleteAdmin(ctx, ad.ID); err != nil {
			return err
		}
		fmt.Printf("deleted admin %s\n", ad.Name)
		return nil

	case "serve":
		fs := flag.NewFlagSet("admin serve", flag.ContinueOnError)
		addr := fs.String("addr", "localhost:8090", "address for the admin site")
		if err := fs.Parse(args); err != nil {
			return err
		}
		admins, err := a.root.ListAdmins(ctx)
		if err != nil {
			return err
		}
		if len(admins) == 0 {
			a.log.Warn("there are no admins, so nobody can log in; add one with paperwait admin add NAME")
		}
		links, err := a.links()
		if err != nil {
			return err
		}
		a.started("admin site")
		return site.Serve(ctx, *addr, admin.Handler(a.root, a.pipeline(), links, a.log), a.log)
	}
	return fmt.Errorf("unknown admin command %q", sub)
}

// admin finds the admin with the name.
func (a *app) admin(ctx context.Context, name string) (store.Admin, error) {
	ad, _, _, _, err := a.root.FindAdmin(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return ad, fmt.Errorf("there's no admin %q (see paperwait admin list)", name)
	}
	return ad, err
}

// enroll makes a two-factor secret for the admin, shows it to scan into an
// authenticator app, and asks for a code from the app to show it worked,
// returning the secret and the code's time step.
func enroll(name string) (string, int64, error) {
	key, err := twofactor.New(name)
	if err != nil {
		return "", 0, err
	}
	qr, err := key.QRText()
	if err != nil {
		return "", 0, err
	}
	fmt.Fprintf(os.Stderr, "\nScan this QR code with an authenticator app on your phone:\n\n%s\n", qr)
	fmt.Fprintf(os.Stderr, "If it won't scan, type this key into the app instead: %s\n\n", key.Secret())
	for range 3 {
		var code string
		fmt.Fprint(os.Stderr, "Code the app shows: ")
		if _, err := fmt.Scanln(&code); err != nil && code == "" {
			return "", 0, err
		}
		step, err := twofactor.Check(key.Secret(), code, 0, time.Now())
		if err == nil {
			return key.Secret(), step, nil
		}
		fmt.Fprintln(os.Stderr, err)
	}
	return "", 0, errors.New("no right code, so nothing was saved; try again")
}

// printBackupCodes shows new backup codes, once.
func printBackupCodes(codes []string) {
	fmt.Println("\nBackup codes, each good once in place of a code from the app when you log in. Keep them")
	fmt.Println("somewhere safe, such as a password manager; they aren't shown again:")
	for _, c := range codes {
		fmt.Println("  " + c)
	}
}
