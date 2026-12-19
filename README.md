# Paperwait

Curated RSS digests on a schedule: group sources into named feeds (newspapers),
give each a cron schedule, and read an edition for every stretch between two of
its runs.

```sh
go build -o bin/paperwait ./cmd/paperwait
bin/paperwait user add you@example.com              # asks for a password
bin/paperwait run                                   # long-running scheduler + web UI
```

Then log in at http://localhost:8080 to add a feed and its sources, or import
them from an OPML file on the feed's settings page.

Everything belongs to an account: its feeds, sources, filters, saved stories,
themes and settings are its own, and nothing is shared between accounts. The CLI
adds and removes accounts (`user add`, `user list`, `user passwd`, `user 2fa-off`,
`user suspend`, `user resume`, `user rm`), and so do the admin site and the admin
API (below); Paperwait has no sign-up page of its own. A suspended account's feeds
aren't fetched and no editions are sent; logging in to it shows only its "Account"
page, saying it's suspended, where it can still change its login and download its
backup and each feed's OPML, but not restore a backup. Its browsers stay signed
in and nothing is deleted. Resuming it picks its feeds up at their next block,
with no editions for the ones it missed.
Commands about feeds work on one account's, named with `-user EMAIL`.

`run` fetches each feed's sources as each block of its schedule ends, and serves
a web UI at http://localhost:8080 (change it with `-addr`, or turn it off with
`-addr ""`). Every feed has a schedule (daily at 06:00 unless you choose
another), which runs in the account's time zone, set under "Settings" (UTC until
then). An edition is one block of it: the stories published between two
runs, rendered from the stored stories with the feed's settings as they are
when you read it, so changes to sections, order or filters show in every
edition straight away. A feed's editions go back to the block of its oldest
stored story, and each links to the one before and after it. Each story in an
edition can be saved for later, to the "Saved" page, which keeps a copy of it
even after its source or feed is removed. Once saved, its "Saved ▾" menu files it
in a folder or unsaves it. Any other web page can be saved too, from the "Saved"
page or `/add` (below), with the title, site name and description the page
gives. The "Saved" page lists stories in no folder first, then each folder,
including empty ones. It makes new folders, and each folder's ⋯ menu renames
it or deletes it, which moves its stories to no folder. Folder names are
matched ignoring case.

A feed can also be delivered by email: set it to "Email" on its settings page, and each edition is sent, as its block
ends, to the address under its account's "Settings". Editions with nothing in them aren't sent,
and each is sent once. A new address is sent a code first, to enter in "Settings" within
15 minutes; until then, editions go to the old one. An account can be sent a code every
5 minutes, five a day. Email latest edition works once every 5 minutes per feed. Sending goes through your SMTP server, which `run` reads
from the environment:

```sh
PAPERWAIT_SMTP_HOST=smtp.example.com   # email is off without it
PAPERWAIT_SMTP_PORT=587                # the default; STARTTLS is used when offered
PAPERWAIT_SMTP_USER=you@example.com
PAPERWAIT_SMTP_PASS=…
PAPERWAIT_SMTP_FROM=you@example.com    # defaults to the user
```

On a server, `deploy/paperwait.service` reads these from `/etc/paperwait/smtp.env`
(see below). A block is recorded as sent before it's sent, so a failed send
isn't tried again; to retry it, set the feed to `web` and back to `email`, then
restart.

Sites without good feeds of their own, such as YouTube channels (whose own
feeds often fail for hours), can be read through [RSSHub](https://docs.rsshub.app),
which makes feeds for them. Run an RSSHub server and point Paperwait at it:

```sh
PAPERWAIT_RSSHUB=http://localhost:1200   # Find feed only asks RSSHub with it
```

Then "Find feed" asks RSSHub first: paste a link such as
`https://www.youtube.com/@name` and it finds RSSHub's feed for it, falling back
to the site's own feed if RSSHub has none or can't make it just now. The source
keeps RSSHub's full address, so it fetches like any other feed, and anything a
site needs, such as a login, is set up in RSSHub rather than Paperwait. On a server,
`PAPERWAIT_RSSHUB` goes in `/etc/paperwait/rsshub.env` (see below).

Paperwait only fetches from public addresses, apart from the RSSHub and Kill the
Newsletter servers you set, so a feed on your own network won't load.

The web UI also creates and deletes feeds, sets schedules, adds, removes and
imports sources (which are fetched as they're added), arranges a feed's sources
into sections by dragging (every source is in a section; a new feed starts with
"General"), and copies or moves selected sources to another
feed. Each source has its own page for its name, feed URL, website, section and
stories per edition, and a feed's settings page holds its schedule and OPML
import and export. To save a link or
add it as a source from elsewhere, such as a bookmarklet or a phone's share
menu, open `/add?url=…&title=…`: it saves the page for later, in a folder if
you name one, or asks which feed and section, then opens that feed's form with
the address filled in, or makes an email source named after the title. On Android, installing Paperwait from Chrome ("Add to home screen") puts it in
the share menu, which opens that page with the shared link. Every page needs
logging in with an account's email and password. The "Account" page changes
them (either needs the current password) and logs out. A new password signs
out the account's other browsers; `paperwait user passwd EMAIL` sets one from the
CLI and signs out all of them. An account without a password, such as the
`owner` account an upgrade makes (below), can't log in until it's given one.
With email set up and `PAPERWAIT_URL` set to the web UI's public address (such as
`https://paperwait.example.com`), the login page offers "Forgot password": it emails
the account a link to set a new password, which works once, for a day, and signs
out all its browsers. It says the same whether or not there's an account for the
email, and sends one link per account every 5 minutes at most.
The "Account" page also turns on two-factor login: after the password, logging
in asks for a code from an authenticator app on your phone. Turning it on signs
out your other browsers and shows 10 backup codes, each good once in place of a
code from the app; keep them somewhere safe, as they aren't shown again. The
"Account" page counts the ones left and makes new ones. If you lose your phone and
your backup codes, an admin turns two-factor login off for you (`paperwait user
2fa-off EMAIL`, or on the admin site). After 5 wrong codes in a row, each one makes
you wait longer before the next, from a minute up to a day. A right code or a new
password ends the wait. Admins wait the same way.

## The admin site
Admins manage accounts on a web UI of their own, apart from the one accounts
use: list them, add them, set their passwords, turn off their two-factor login,
suspend and resume them, and delete them. An admin isn't an account and has no feeds; it's made from the
CLI only, and always logs in with its name, its password and a code from an
authenticator app, or one of its backup codes:

```sh
bin/paperwait admin add boss       # asks for a password, shows a QR code to scan, asks for a code, shows backup codes
bin/paperwait admin serve          # the admin site, at http://localhost:8090 (change it with -addr)
```

With email set up and `PAPERWAIT_URL` set (as for "Forgot password", above), adding an
account there takes only an email: it's sent a link to set its password, which
works once, for a day; after that, "Forgot password" sends a new one. If the email
can't be sent, the account isn't added, so you can try again. The list shows who
hasn't set a password yet, and an account's page has Resend invite for them, or
Send password reset for an account with a password; either sends a new link, at
most every 5 minutes, and the last one stops working. Without email set up, you set
the account's password yourself.

A session there ends 15 minutes after logging in, however much it's used. `admin
passwd NAME` and `admin 2fa NAME` (a new QR code and backup codes, such as after
losing your phone) sign the admin out; `admin codes NAME` makes new backup codes,
as does Your login on the admin site (given the password and a code from the app);
`admin list` counts each admin's backup codes left, and `admin rm NAME` deletes one.
The admin site has the same top bar and sidebar as the account site, with its
own links (Accounts, Your login), in its default look: it has no settings. It
logs each login, logout and change it makes as `admin action`, with the admin,
the address and the account, so `journalctl -u paperwait-admin` shows who did
what.
`admin serve` is its own process, so it can run only while you need it, and the
account site and scheduler keep going whatever it does.

## The admin API
The admin API lets a program manage accounts, such as a hosted service's sign-up
page: it adds them, looks them up, suspends and resumes them, and deletes them, calling the same code as the
CLI and the admin site. Each program gets a token of its own, made from the CLI:

```sh
bin/paperwait api token add signup   # prints the token once; keep it now
bin/paperwait api serve              # the API, at http://localhost:8091 (change it with -addr)
```

Requests send the token as `Authorization: Bearer TOKEN`, and speak JSON:

- `POST /accounts` with `{"email": "…"}` adds an account with no password and
  emails it a link to set one (as "Forgot password" does), so `api serve` needs the
  SMTP settings and `PAPERWAIT_URL`. It answers 201 and the account, 409 if
  there's one with the email already, or 500 if the email couldn't be sent, which
  leaves no account behind, so it can be tried again.
- `GET /accounts/{id}` answers the account.
- `POST /accounts/{id}/suspend` and `POST /accounts/{id}/resume` suspend it and
  resume it, and answer the account. Either is fine to repeat.
- `DELETE /accounts/{id}` deletes it with everything it has, and answers
  `{"leftovers": […]}`: the pages where any email sources it couldn't delete can be
  deleted by hand.

An account is `{"id", "email", "has_password", "two_factor", "suspended",
"created_at"}`, and a
failure is `{"error": "…"}`. Each change is logged as `api action`, with the
token's name and the account. `api token list` lists the tokens, and `api token rm
NAME` deletes one, so what used it can't any more.

Run `bin/paperwait help` for all commands. Data is in `~/.local/share/paperwait`.

## Email sources
A source can also be an email address: newsletters and alerts, which would
otherwise arrive one at a time through the day, come in each edition with the
rest. Press + Email source on a feed's page and name the source (Newsletters).
It gets its own address: subscribe to things with it, or forward mail to it.
Each email becomes a story, its subject the headline, and opens in full, so a
link confirming a subscription works from the edition it arrives in. Deleting
the source unsubscribes from everything sent to it: its address stops taking
mail, unless a copy of the source in another feed still has it.

Paperwait makes these with [Kill the Newsletter](https://kill-the-newsletter.com),
which turns the mail sent to an address into a feed. Point Paperwait at it:

```sh
PAPERWAIT_KTN=https://kill-the-newsletter.com   # or your own server
```

The source is that feed, so it fetches like any other. Kill the Newsletter keeps
about 512 KB of mail for each address, and nothing older than 30 days, so a
source that gets a lot of large mail on a weekly schedule can lose some before
it's fetched. The source's feed URL holds its address, and anyone with it can
read the mail or delete the address, so keep OPML and backup files with email
sources in them to yourself. On a server, `PAPERWAIT_KTN` goes in
`/etc/paperwait/ktn.env` (see below).

## Running on a server
`deploy/deploy.sh [user@]host` builds Paperwait for linux/amd64, installs it as
`/usr/local/bin/paperwait` with a systemd service (`deploy/paperwait.service`) that
runs as its own `paperwait` user, and restarts it. The remote user needs sudo; the
script asks for its password once. Run it again to deploy each new version:
database changes are applied when Paperwait starts, and a restart never resends an
edition that was already emailed. Before applying them, Paperwait copies the
database beside it, as `paperwait-before-update-DATE.db`, keeping the newest three,
and logs where; if it can't make the copy, it stops without changing anything. An
older Paperwait won't open a database a newer one has updated, so to go back,
deploy the older version and put that copy back (see Backups, below).
`paperwait version` prints the version and the database version it knows, and each
service logs its version as it starts.

Upgrading from before accounts puts everything there was into one account
called `owner`, with the password that was set, if any, and browsers stay
logged in. Change its email on the "Account" page, or give it a password
first with `paperwait user passwd owner`.

The service starts on boot and restarts if it crashes. On the server:
- data is in `/var/lib/paperwait/paperwait.db`; run the CLI against it with
  `sudo -u paperwait paperwait -db /var/lib/paperwait/paperwait.db COMMAND`
- SMTP settings go in `/etc/paperwait/smtp.env` (`KEY=value` lines, no `export`),
  readable by root only (`sudo chmod 600`); restart after changing it
- RSSHub runs best in Docker, on the server's localhost only so it needs no
  password: `sudo docker run -d --name rsshub --restart unless-stopped -p
  127.0.0.1:1200:1200 diygod/rsshub`, then put `PAPERWAIT_RSSHUB=http://localhost:1200`
  in `/etc/paperwait/rsshub.env` and restart Paperwait. Update RSSHub now and then, as
  its fixes for sites that change are the point of it: `sudo docker pull
  diygod/rsshub`, then remove the container and run it again
- for email sources, put `PAPERWAIT_KTN=https://kill-the-newsletter.com` in
  `/etc/paperwait/ktn.env` and restart Paperwait
- `systemctl status paperwait`, and `sudo journalctl -u paperwait -f` for the log
  (`delivered` and `delivery failed` lines are about email)
- the web UI is on the server's `localhost:8080`; reach it from your machine
  with `ssh -L 8081:localhost:8080 host` and open http://localhost:8081, which
  leaves 8080 free for a local build
- the admin site is a second service, `deploy/paperwait-admin.service`, which the
  deploy installs but doesn't start. Add an admin with `sudo -u paperwait paperwait
  -db /var/lib/paperwait/paperwait.db admin add NAME`, then `sudo systemctl enable
  --now paperwait-admin` to keep it running (or `start` it when you need it and
  `stop` it after). It's on the server's `localhost:8090`: reach it with `ssh -L
  8090:localhost:8090 host`, or give it its own site in your web server, such as
  `admin.example.com`, so it has its own cookies
- the admin API is a third service, `deploy/paperwait-api.service`, also installed
  but not started. Put `PAPERWAIT_URL=https://…` (the web UI's public address) in
  `/etc/paperwait/url.env`, which all three services read; add a token with `sudo -u
  paperwait paperwait -db /var/lib/paperwait/paperwait.db api token add NAME`;
  then `sudo systemctl enable --now paperwait-api`. It listens on the server's
  `localhost:8091` only, for programs on the same server
- failed logins (a wrong password or code, on either site, or a wrong API token) are logged as `login
  failed` with the address they came from. If fail2ban is installed, the deploy
  adds a jail (`deploy/fail2ban`) banning an address from the web ports for an hour
  after 5 in 10 minutes. Behind a web server, the address is taken from the
  `X-Real-IP` header, so the web server must set it for each site, as nginx does
  with `proxy_set_header X-Real-IP $remote_addr;`; without it, every failure looks
  like it came from the server itself

A local build has its own database, so it can run alongside the server. Without
the `PAPERWAIT_SMTP_` settings it never sends email. Leave `PAPERWAIT_KTN` unset too
when it has the server's feeds: deleting an email source or feed there would
delete the address the server still reads. To try changes on your real
feeds, copy the server's setup in (a backup leaves out delivery and the email
address, so feeds come in web only):

```sh
ssh host 'sudo -u paperwait paperwait -db /var/lib/paperwait/paperwait.db -user you@example.com config export' > backup.json
go run ./cmd/paperwait -user you@example.com config import backup.json   # or -db /tmp/test.db to keep it apart
go test ./...                                   # before deploying
```

### Backups
There are two kinds. `config export` (above) writes one account's setup as
JSON: its settings, themes, filters, feeds and sources, but not its stories,
editions, saved stories, login or delivery. It's for moving an account or
keeping its setup in git. A copy of the database has everything, every account
included, so make one before each deploy and now and then:

```sh
sudo -u paperwait paperwait -db /var/lib/paperwait/paperwait.db backup /var/lib/paperwait/paperwait-$(date +%F).db
```

Paperwait keeps running while it's made, and the copy is readable only by the
`paperwait` user. It holds two-factor secrets and source addresses with tokens
in them, so keep copies you move off the server to yourself. To put one back,
with DATE the one in its name:

```sh
sudo systemctl stop paperwait paperwait-admin paperwait-api
sudo cp /var/lib/paperwait/paperwait-DATE.db /var/lib/paperwait/paperwait.db
sudo rm -f /var/lib/paperwait/paperwait.db-wal /var/lib/paperwait/paperwait.db-shm
sudo chown paperwait:paperwait /var/lib/paperwait/paperwait.db
sudo chmod 600 /var/lib/paperwait/paperwait.db
sudo systemctl start paperwait     # and the admin site and API, if you run them
```

A copy made before an update goes back the same way. Restore a copy with the
same version of Paperwait or a newer one, which updates it as it starts; an older
one refuses it.

## Changes and security
What changed in each release, with notes for upgrading, is in
[CHANGELOG.md](CHANGELOG.md). To report a security problem, see
[SECURITY.md](SECURITY.md).

## Layout
The architecture, design principles and conventions are in
[DESIGN.md](DESIGN.md).

## License
Copyright (C) 2026 Spencer Miller

Paperwait is free software: you can redistribute it and/or modify it under the
terms of the GNU Affero General Public License as published by the Free Software
Foundation, either version 3 of the License, or (at your option) any later
version.

Paperwait is distributed in the hope that it will be useful, but WITHOUT ANY
WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A
PARTICULAR PURPOSE. See the GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License along
with Paperwait, in [LICENSE](LICENSE). If not, see <https://www.gnu.org/licenses/>.

The name Paperwait is a trademark, which the license doesn't cover: see
[TRADEMARKS.md](TRADEMARKS.md).
