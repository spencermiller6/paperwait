# myfeed

Curated RSS digests on a schedule: group sources into named feeds (newspapers),
give each a cron schedule, and get a rendered edition on time.

Deliveries currently go to HTML files (`internal/deliver.File`). To send email,
implement `deliver.Deliverer` and pick it in `cmd/myfeed/main.go`.

```sh
go build -o bin/myfeed ./cmd/myfeed
bin/myfeed feed add Morning -schedule "0 6 * * *" -tz America/Los_Angeles
bin/myfeed import Morning subscriptions.opml     # or: source add Morning URL
bin/myfeed build Morning -preview -open          # render now without saving the edition
bin/myfeed run                                   # long-running scheduler + web UI
```

`run` also serves a web UI at http://localhost:8080 (change it with `-addr`, or
turn it off with `-addr ""`). It does everything the CLI does: create and delete
feeds, set schedules, add, remove and import sources, fetch, preview and publish,
and browse past editions. Publishing and reading are kept apart: each edition is
archived as it was published, under the feed's name at the time, and stays when
the feed is renamed or deleted; deleting an edition doesn't change what its feed
publishes next.
Every feed has a schedule (daily at 06:00 unless you choose another), and each
edition has exactly the stories published between two of its runs; runs missed
while myfeed was off get their editions when it's back, and Publish now puts a
preview of the next edition in the archive, which the full one replaces when its
run comes. The Editions page lists
feeds or all editions; a feed's page there is a timeline of every block of its
schedule since it was made, and a block without an edition is made when you
open it. Each edition links to the one before and after it on that timeline. A feed's page arranges its
sources into nested sections by dragging, copies or moves ticked sources to
another feed, and each source has its own page for its name, feed URL,
website, section and stories per edition. A feed's settings page holds its
schedule and OPML import and export (`myfeed export FEED` does the same from
the CLI). It has no login, so on
a server keep it on localhost and put a reverse proxy with authentication in front.

Run `bin/myfeed help` for all commands. Data is in `~/.local/share/myfeed`.

## Layout
- `internal/store` – SQLite schema and queries
- `internal/fetch` – concurrent RSS/Atom fetching (gofeed)
- `internal/opml` – OPML import
- `internal/digest` – edition assembly and templates
- `internal/deliver` – delivery interface + file implementation
- `internal/pipeline`, `internal/scheduler` – orchestration and cron
- `internal/web` – browser UI for managing feeds and reading editions
