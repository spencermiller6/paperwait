# paperwait

Curated RSS digests on a schedule: group sources into named feeds (newspapers),
give each a cron schedule, and read an edition for every stretch between two of
its runs.

```sh
go build -o bin/paperwait ./cmd/paperwait
bin/paperwait user add you@example.com              # asks for a password
bin/paperwait -user you@example.com feed add Morning -schedule "0 6 * * *" -tz America/Los_Angeles
bin/paperwait -user you@example.com import Morning subscriptions.opml   # or: source add Morning URL
bin/paperwait run                                   # long-running scheduler + web UI
bin/paperwait -user you@example.com latest Morning -open   # open the latest edition
```

Everything belongs to an account: its feeds, sources, filters, saved stories,
themes and settings are its own, and nothing is shared between accounts. The CLI
adds and removes accounts (`user add`, `user list`, `user passwd`, `user 2fa-off`,
`user rm`), and so does the admin site (below); there's no signing up on the web.
Commands about feeds work on one account's, named with `-user EMAIL`.

`run` fetches each feed's sources as each block of its schedule ends, and serves
a web UI at http://localhost:8080 (change it with `-addr`, or turn it off with
`-addr ""`). Every feed has a schedule (daily at 06:00 unless you choose
another). An edition is one block of it: the stories published between two
runs, rendered from the stored stories with the feed's settings as they are
when you read it, so changes to sections, order or filters show in every
edition straight away. A feed's editions go back to the block of its oldest
stored story, and each links to the one before and after it. Each story in an
edition can be saved for later, to the Saved page, which keeps a copy of it
even after its source or feed is removed. Once saved, its Saved ▾ menu files it
in a folder or unsaves it. Any other web page can be saved too, from the Saved
page or `/add` (below), with the title, site name and description the page
gives. The Saved page lists stories in no folder first, then each folder,
including empty ones. It makes new folders, and each folder's ⋯ menu renames
it or deletes it, which moves its stories to no folder. Folder names are
matched ignoring case.

A feed can also be delivered by email: set it to Email on its settings page (or
`paperwait feed set NAME -deliver email`), and each edition is sent, as its block
ends, to the address under its account's Settings. Editions with nothing in them aren't sent,
and each is sent once. Sending goes through your SMTP server, which `run` reads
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
which makes feeds for them. Run an RSSHub server and point paperwait at it:

```sh
PAPERWAIT_RSSHUB=http://localhost:1200   # Find feed only asks RSSHub with it
```

Then Find feed asks RSSHub first: paste a link such as
`https://www.youtube.com/@name` and it finds RSSHub's feed for it, falling back
to the site's own feed if RSSHub has none or can't make it just now. The source
keeps RSSHub's full address, so it fetches like any other feed, and anything a
site needs, such as a login, is set up in RSSHub rather than paperwait. On a server,
`PAPERWAIT_RSSHUB` goes in `/etc/paperwait/rsshub.env` (see below).

The web UI also creates and deletes feeds, sets schedules, adds, removes and
imports sources (which are fetched as they're added), arranges a feed's sources
into nested sections by dragging (every source is in a section; a new feed starts
with General), and copies or moves ticked sources to another
feed. Each source has its own page for its name, feed URL, website, section and
stories per edition, and a feed's settings page holds its schedule and OPML
import and export (`paperwait export FEED` does the same from the CLI). To save a link or
add it as a source from elsewhere, such as a bookmarklet or a phone's share
menu, open `/add?url=…&title=…`: it saves the page for later, in a folder if
you name one, or asks which feed and section, then opens that feed's form with
the address filled in, or makes an email source named after the title. On Android, installing paperwait from Chrome (Add to home screen) puts it in
the share menu, which opens that page with the shared link. Every page needs
logging in with an account's email and password. Settings › Account changes
them (either needs the current password) and logs out. A new password signs
out the account's other browsers; `paperwait user passwd EMAIL` sets one from the
CLI and signs out all of them. An account without a password, such as the
`owner` account an upgrade makes (below), can't log in until it's given one.
Settings › Account also turns on two-factor login: after the password, logging
in asks for a code from an authenticator app on your phone. Turning it on signs
out your other browsers and shows 10 backup codes, each good once in place of a
code from the app; keep them somewhere safe, as they aren't shown again. Settings
› Account counts the ones left and makes new ones. If you lose your phone and
your backup codes, an admin turns two-factor login off for you (`paperwait user
2fa-off EMAIL`, or on the admin site).

## The admin site
Admins manage accounts on a web UI of their own, apart from the one accounts
use: list them, add them, set their passwords, turn off their two-factor login
and delete them. An admin isn't an account and has no feeds; it's made from the
CLI only, and always logs in with its name, its password and a code from an
authenticator app, or one of its backup codes:

```sh
bin/paperwait admin add boss       # asks for a password, shows a QR code to scan, asks for a code, shows backup codes
bin/paperwait admin serve          # the admin site, at http://localhost:8090 (change it with -addr)
```

A session there ends 15 minutes after logging in, however much it's used. `admin
passwd NAME` and `admin 2fa NAME` (a new QR code and backup codes, such as after
losing your phone) sign the admin out; `admin codes NAME` makes new backup codes,
as does Your login on the admin site (given the password and a code from the app);
`admin list` counts each admin's backup codes left, and `admin rm NAME` deletes one.
The admin site has the same top bar and ☰ menu as the account site, with its
own links (Accounts, Your login), in its default look: it has no settings. It
logs each login, logout and change it makes as `admin action`, with the admin,
the address and the account, so `journalctl -u paperwait-admin` shows who did
what.
`admin serve` is its own process, so it can run only while you need it, and the
account site and scheduler keep going whatever it does.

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

paperwait makes these with [Kill the Newsletter](https://kill-the-newsletter.com),
which turns the mail sent to an address into a feed. Point paperwait at it:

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
`deploy/deploy.sh [user@]host` builds paperwait for linux/amd64, installs it as
`/usr/local/bin/paperwait` with a systemd service (`deploy/paperwait.service`) that
runs as its own `paperwait` user, and restarts it. The remote user needs sudo; the
script asks for its password once. Run it again to deploy each new version:
database changes are applied when paperwait starts, and a restart never resends an
edition that was already emailed.

Upgrading from before accounts puts everything there was into one account
called `owner`, with the password that was set, if any, and browsers stay
logged in. Change its email under Settings › Account, or give it a password
first with `paperwait user passwd owner`.

The service starts on boot and restarts if it crashes. On the server:
- data is in `/var/lib/paperwait/paperwait.db`; run the CLI against it with
  `sudo -u paperwait paperwait -db /var/lib/paperwait/paperwait.db COMMAND`
- SMTP settings go in `/etc/paperwait/smtp.env` (`KEY=value` lines, no `export`),
  readable by root only (`sudo chmod 600`); restart after changing it
- RSSHub runs best in Docker, on the server's localhost only so it needs no
  password: `sudo docker run -d --name rsshub --restart unless-stopped -p
  127.0.0.1:1200:1200 diygod/rsshub`, then put `PAPERWAIT_RSSHUB=http://localhost:1200`
  in `/etc/paperwait/rsshub.env` and restart paperwait. Update RSSHub now and then, as
  its fixes for sites that change are the point of it: `sudo docker pull
  diygod/rsshub`, then remove the container and run it again
- for email sources, put `PAPERWAIT_KTN=https://kill-the-newsletter.com` in
  `/etc/paperwait/ktn.env` and restart paperwait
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
- failed logins (a wrong password or code, on either site) are logged as `login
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

## Layout
paperwait has three parts: a builder that aggregates, a reader
that presents, and management, which coordinates both.
- `internal/builder` – fetching feeds as their blocks end; `fetch` (RSS/Atom,
  gofeed), `ktn` (making email sources with Kill the Newsletter) and
  `schedule` (cron, and the schedule picker) below it
- `internal/reader` – rendering a block of a feed into an edition; `archive`
  (the reading pages), `deliver` (sending editions as blocks end, by email or
  any mode added later), `site` (the frame every page shares) and `theme` below it
- `internal/manage` – `panel` (the settings pages), `config` (backups) and
  `opml` (import and export)
- `internal/store` – the SQLite database, its queries in files named for the
  part that owns them
- `internal/web` – puts the reader's and management's pages together in one site

## License
Copyright (C) 2026 Spencer Miller

paperwait is free software: you can redistribute it and/or modify it under the
terms of the GNU Affero General Public License as published by the Free Software
Foundation, either version 3 of the License, or (at your option) any later
version.

paperwait is distributed in the hope that it will be useful, but WITHOUT ANY
WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A
PARTICULAR PURPOSE. See the GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License along
with paperwait, in [LICENSE](LICENSE). If not, see <https://www.gnu.org/licenses/>.

The name paperwait is a trademark, which the license doesn't cover: see
[TRADEMARKS.md](TRADEMARKS.md).
