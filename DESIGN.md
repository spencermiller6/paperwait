# Design

How paperwait is put together, the principles it's built on, and the
conventions settled as it goes. Read this before changing the code. When a
change settles something worth keeping, or makes a line here wrong, update this
file in the same commit. Keep each line short, and drop ones that stop being
true. This isn't a history; that's git's job.

## Architecture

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

## Design principles

- **Builder and reader are separate components.** The builder aggregates:
  it fetches sources, stores stories, and announces when each block of a
  feed's schedule is complete. The reader delivers and presents that
  content: how it's rendered and navigated on the web, what emails look
  like and when they're sent. The builder doesn't depend on the reader, or
  know how its content is shown; the reader only reads what the builder
  stores.
- **Management only coordinates.** Management (the settings pages, the CLI,
  config and OPML import/export) is the user's control panel for both sides.
  It takes the user's input and calls the builder's and reader's own
  functions; rules about sources, schedules, rendering or layout live in
  those sides, never in management. Dependencies run one way: management →
  reader → builder. In the code: `internal/builder`, `internal/reader` and
  `internal/manage`; `internal/store` is the shared database, with each
  side's queries in files named for it.
- **The schedule defines editions.** An edition is one block of the feed's
  schedule: the stories published between two runs. Not "everything since
  you last looked", and there's no publishing early on demand.
- **Don't expose the machinery.** The reader shouldn't reveal whether an
  edition was generated on time, later, or not yet.
- **The builder checks in reliably.** Design for an always-on server; don't
  build machinery for catching up after long downtime.
- **Accounts keep apart.** Each account is its own paperwait: its feeds, filters,
  saved stories and settings are its own, and nothing is shared between
  accounts. Accounts are made by an admin, from the CLI or the admin site,
  never signed up for on the web. Admins aren't accounts: they're made from
  the CLI only, and log in to the admin site, a separate process with its own
  login, two-factor always, and sessions that end after a fixed time.
  Sharing between accounts comes later, if at all.
- **Build what's asked, in patterns that last.** Reuse the project's existing
  patterns and code before adding new machinery, and keep both small enough to
  maintain. Don't build features, options or edge-case handling nobody asked
  for: propose them first. When something's edge cases would cost more than
  it's worth, say so; dropping it is still an option.

## Conventions

How things are done here, beyond the principles above: what a newcomer
couldn't tell from the code alone.

- **New pages copy an existing one.** Start a page's template from a similar
  existing page (the `.masthead` heading, sections marked `data-toc`, the form
  layout), and compare the two in the browser before calling it done.
- **Help text is marked `help`.** Hints, page introductions and empty-list
  messages get `class="help"`, so the Help text setting can hide them.
  Warnings about what an action does, and lines reporting state, don't.
- **Branches: `main` is releases, `develop` is work.** Commit to `develop`,
  never to `main`. Work that needs several commits goes on a
  `feature/<short-name>` branch cut from `develop`, merged back into
  `develop` when done. The maintainer decides when to release, i.e. merge
  `develop` into `main`.
