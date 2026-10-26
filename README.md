# myfeed

Curated RSS digests on a schedule: group sources into named feeds (newspapers),
give each a cron schedule, and read an edition for every stretch between two of
its runs.

```sh
go build -o bin/myfeed ./cmd/myfeed
bin/myfeed feed add Morning -schedule "0 6 * * *" -tz America/Los_Angeles
bin/myfeed import Morning subscriptions.opml     # or: source add Morning URL
bin/myfeed run                                   # long-running scheduler + web UI
bin/myfeed latest Morning -open                  # open the latest edition
```

`run` fetches each feed's sources as each block of its schedule ends, and serves
a web UI at http://localhost:8080 (change it with `-addr`, or turn it off with
`-addr ""`). Every feed has a schedule (daily at 06:00 unless you choose
another). An edition is one block of it: the stories published between two
runs, rendered from the stored stories with the feed's settings as they are
when you read it, so changes to sections, order or filters show in every
edition straight away. A feed's editions go back to the block of its oldest
stored story, and each links to the one before and after it. Each story in an
edition can be saved for later, to the Saved page, which keeps a copy of it
even after its source or feed is removed.

A feed can also be delivered by email: set it to Email on its settings page (or
`myfeed feed set NAME -deliver email`), and each edition is sent, as its block
ends, to the address under Settings. Editions with nothing in them aren't sent,
and each is sent once. Sending goes through your SMTP server, which `run` reads
from the environment:

```sh
MYFEED_SMTP_HOST=smtp.example.com   # email is off without it
MYFEED_SMTP_PORT=587                # the default; STARTTLS is used when offered
MYFEED_SMTP_USER=you@example.com
MYFEED_SMTP_PASS=…
MYFEED_SMTP_FROM=you@example.com    # defaults to the user
```

On a server, `deploy/myfeed.service` reads these from `/etc/myfeed/smtp.env`.

The web UI also creates and deletes feeds, sets schedules, adds, removes and
imports sources (which are fetched as they're added), arranges a feed's sources
into nested sections by dragging (every source is in a section; a new feed starts
with General), and copies or moves ticked sources to another
feed. Each source has its own page for its name, feed URL, website, section and
stories per edition, and a feed's settings page holds its schedule and OPML
import and export (`myfeed export FEED` does the same from the CLI). It has no
login, so on a server keep it on localhost and put a reverse proxy with
authentication in front.

Run `bin/myfeed help` for all commands. Data is in `~/.local/share/myfeed`.

## Layout
myfeed has three parts: a builder that aggregates, a reader
that presents, and management, which coordinates both.
- `internal/builder` – fetching feeds as their blocks end; `fetch` (RSS/Atom,
  gofeed) and `schedule` (cron, and the schedule picker) below it
- `internal/reader` – rendering a block of a feed into an edition; `archive`
  (the reading pages), `deliver` (sending editions as blocks end, by email or
  any mode added later), `site` (the frame every page shares) and `theme` below it
- `internal/manage` – `panel` (the settings pages), `config` (backups) and
  `opml` (import and export)
- `internal/store` – the SQLite database, its queries in files named for the
  part that owns them
- `internal/web` – puts the reader's and management's pages together in one site
