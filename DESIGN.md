# Design

How Paperwait is put together, the principles it's built on, and the
conventions settled as it goes. Read this before changing the code. When a
change settles something worth keeping, or makes a line here wrong, update this
file in the same commit. Keep each line short, and drop ones that stop being
true. This isn't a history; that's git's job.

## Architecture

Paperwait has three parts: a builder that aggregates, a reader
that presents, and management, which coordinates both.
- `internal/builder` – fetching feeds as their blocks end; `fetch` (RSS/Atom,
  gofeed), `ktn` (making email sources with Kill the Newsletter) and
  `schedule` (cron, and the schedule picker) below it
- `internal/reader` – rendering a block of a feed into an edition; `archive`
  (the reading pages), `deliver` (sending editions as blocks end, by email or
  any mode added later), `site` (the frame every page shares) and `theme` below it
- `internal/manage` – `panel` (the settings pages), `config` (backups),
  `opml` (import and export), `login`, `accounts` (what admins do to
  accounts), `admin` (the admin site) and `api` (the admin API)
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
- **The CLI and the web share each action.** When both can do something,
  its rules and steps (checking input, storing, fetching) are one function
  they both call, like `accounts.Suspend`. The CLI and the
  web only read the input and show the result, so the two can't drift apart.
  The admin API is one more front end of the same kind: what it does to
  accounts is the `accounts` functions the CLI and the admin site call.
- **The schedule defines editions.** An edition is one block of the feed's
  schedule: the stories published between two runs. Not "everything since
  you last looked", and there's no publishing early on demand. Every feed's
  schedule runs in its account's time zone, a setting, and the account's
  dates and times show in it.
- **Editions last a year.** An edition is kept for a year after it ends, and
  a story as long as its edition; saving a story keeps a copy for good.
  Fetching doesn't store a story again once its edition has expired: dated
  ones by their date, undated ones (dated when first fetched) by a record of
  each one deleted.
- **The database only moves forward.** Its version (one per migration) only
  goes up. Before updating a database, Paperwait copies it beside itself,
  keeping the newest three such copies, and doesn't update it if the copy
  fails. A Paperwait older than a database refuses to open it, so going back
  means putting the copy back.
- **Don't expose the machinery.** The reader shouldn't reveal whether an
  edition was generated on time, later, or not yet.
- **Algorithm-free.** Paperwait is deterministic: it does what the user tells
  it to, nothing more and nothing less. It doesn't keep track of what users
  do, or learn from it. What an edition shows depends only on its stories,
  their dates and the user's own settings and filters, and filters have no
  weights or scores. A prefer filter decides which stories fill an
  edition's caps first, and, if the story order puts it there, sorts the
  stories it matches first; a story matches or it doesn't. It never adds
  stories.
- **The builder checks in reliably.** Design for an always-on server; don't
  build machinery for catching up after long downtime.
- **Accounts keep apart.** Each account is its own Paperwait: its feeds, filters,
  saved stories and settings are its own, and nothing is shared between
  accounts. Accounts are made by an admin, from the CLI or the admin site, or
  by a program holding an API token, through the admin API; Paperwait has no
  sign-up page of its own. With email set up, the admin site and the API
  email a new account a link to set its own password. An admin can suspend an account: its feeds stop,
  and it can only reach its "Account" page, to take its data away; nothing is
  deleted beyond the usual: editions still expire after a year, and saved
  stories are kept. Admins aren't accounts: they're made from the CLI only, and log in
  to the admin site, a separate process with its own login, two-factor
  always, and sessions that end after a fixed time.
  Sharing between accounts comes later, if at all.
- **Build what's asked, in patterns that last.** Reuse the project's existing
  patterns and code before adding new machinery, and keep both small enough to
  maintain. Don't build features, options or edge-case handling nobody asked
  for: propose them first. When something's edge cases would cost more than
  it's worth, say so; dropping it is still an option. Write each thing once:
  when the same thing is needed a second time, share the first, don't copy it.

## Conventions

How things are done here, beyond the principles above: what a newcomer
couldn't tell from the code alone.

- **New pages copy an existing one.** Start a page's template from a similar
  existing page (the `.masthead` heading, sections marked `data-toc`, the form
  layout), and compare the two in the browser before calling it done. Copy
  the layout, not shared pieces: an action, a control or anything else on
  more than one page is drawn by one shared template that each page uses.
- **One home per action.** Each action has one page it's done from; other
  pages may link to that page but don't repeat its buttons. Reading editions
  belongs to the "Editions" pages; "Feeds" and a feed's page are for managing.
  A page doesn't repeat another page's contents as a section either; it
  links to that page.
- **Sections are `<section>`s, their heading first.** A page's sections, the
  ones the sidebar lists, are `<section>`s marked `data-toc`, holding all of
  their content. The heading sticks under the bar while its section is on
  screen, and leaves with its section.
- **Sections don't nest.** A feed's sections are one level, as are the
  groups on every other page. Folders inside folders, in OPML or in backups
  from before this, become one section named for their path ("Tech – Go",
  by `store.SectionName`), so any OPML file still imports whole; export
  writes one folder per section.
- **An edition's only headings are its sections.** A section's stories are
  one list, and each story names its source first in its meta line, like its
  author. A source that should come first gets a section of its own.
- **The account orders stories, by keys it arranges.** The story order on
  "Settings" is prefer filters, source order and date (newest or oldest
  first), each on or off: the first that's on decides, and each next one
  breaks its ties.
  Stories still tied are each source's in turn, newest first, which is also
  the default order. It's only an order: which stories fill each source's
  cap doesn't change with it.
- **Lists are grouped most relevant first.** A long list, like "Editions" or a
  list of filters, is split into `data-toc` sections, the most relevant group
  first, and a group with nothing in it is left out.
- **The web edition is the email's.** An edition on the web shows what its
  email does; it adds only what email can't do (story actions, arrows to the
  editions either side), never other views of its stories. Seeing more of a
  section or source is set up in the feed.
- **Empty editions are skipped, not hidden.** An edition with no stories
  isn't emailed, and the arrows on an edition go to the nearest ones with
  stories (looking up to a year away). It still opens from its feed's list
  of editions, saying nothing came in.
- **The CLI is for running the server:** starting it, setting it up, accounts
  and admins, recovery, and backups (`config export`/`import`, and `backup`
  for the whole database). Everything else
  is web only. An admin API endpoint doesn't need a matching command, or the
  reverse.
- **Changes go in the changelog as they're made.** Each change people would
  notice gets a line under Unreleased in `CHANGELOG.md`, in the same commit.
- **Only names are capitalized, and labels are quoted.** Mid-sentence, kinds
  of things are lowercase: a source, a section, a prefer filter. A reference
  to something on screen, like a page, button or choice, uses its label
  exactly, in double quotes: choose "Only", press "Apply", under "Settings".
  A link to it needs no quotes.
- **Paperwait is capitalized as a name.** Text and comments say "Paperwait".
  The command, and what's named after it (files, paths, services, cookies,
  the OPML namespace), stay lowercase.
- **American English.** All text, from UI and messages to comments and docs,
  uses American spelling (color, canceled, -ize). Names fixed elsewhere, like
  `aria-labelledby`, keep theirs.
- **Test each behavior where it's cheapest to show.** Rules get their
  package's tests; pages are tested through `internal/web`, against the whole
  site; CLI commands through `cmd/paperwait`, which runs `run` on a throwaway
  database. Aim to cover behaviors, not every function.
- **Interfaces only where something varies.** Add one when there are two
  implementations or a test needs a stand-in (like `deliver.Mode`), not
  ahead of time. Go has no inheritance; share code by composition.
- **Help text is marked `help`.** Hints, page introductions and empty-list
  messages get `class="help"`, so the Help and labels setting can hide them. Warnings about what an
  action does, and lines reporting state, don't.
- **Item actions go in ⋯ menus, and can be pinned to items.** Every action on
  an item is one of `site.ItemActions`: one setting shows it as an icon on its
  items instead, on every page, and one name labels it everywhere ("Delete",
  not "Delete feed"; its confirm says what goes). The shared `act-*` templates in
  the layout draw every action's button; a page only lists which actions its
  items have. One that needs more than a press, like choosing a folder, opens
  what it needs in a dialog in the middle of the screen, from its line in
  the menu or its pinned icon. A page's own actions that need typing, like
  "Add story" and "New folder" on "Saved", are buttons opening their form in the
  same dialog; it opens with nothing in it picked. What the page behind it does
  (nothing, blur or dim) is the "Behind popups" setting's, not a CSS theme's. "Select" is the item's checkbox: pinned, it
  always shows; otherwise "Select" in a ⋯ menu selects the item and shows every
  checkbox until none is selected. Forms acting on selected items show only
  while one is selected, pinned to the bottom of the window like the
  settings page's "Cancel" and "Apply". The site says "selected", never
  "ticked". An action that's on for its item, like "Save" on a
  saved story, says so where it is: its icon filled, with a note beside it
  (the story's folder), or its menu line saying it ("Saved in Reading"),
  repeated in the item's meta line so it shows without opening the menu.
  An on/off action with nothing more to say, like a feed's "Pin", names what
  pressing it does instead ("Unpin from sidebar").
- **The site's links are in the sidebar.** The top bar holds only ☰ and the
  site's name; the sidebar lists the site's pages, with the current page's
  sections under its link, and nothing deeper: two levels at most. It lists
  no other pages under a link, such as the feeds under "Feeds"; the pages
  themselves list those. Without JavaScript the links stay in the bar.
- **Feeds can be pinned to the links.** A feed pinned from "Feeds" is linked
  before "Editions", in the sidebar, opening its latest edition. On
  its editions its link is the current one, with their sections under it,
  rather than "Editions". A pinned feed can be home; once it's unpinned or
  deleted, "Editions" is.
- **Saving doesn't add to history.** A form that posts is sent from the
  page, and the page it leads to takes the form's place in the browser's
  history, so Back goes where it would have gone from the form. A page kept
  from before a save loads afresh when Back returns to it. Forms with a
  password post as usual, for password managers; without JavaScript every
  form does.
- **Picking up goes left, acting goes right.** Controls that pick an item up
  without changing it (its checkbox, its drag handle) go before it; actions on
  it go after, with pinned ones just left of its ⋯. All are centered on the
  item, so titles line up and nothing that acts sits beside a checkbox.
  Drag handles have their own "Show"/"Hide" setting.
- **Settings apply together.** The settings page is one form with one "Cancel"
  and "Apply", shown once something changes; applying checks every value
  first, so one wrong value changes nothing. Anything that acts straight
  away, with its own button, lives on another page: the login and backups
  on "Account", filters on "Filters". The one exception is importing a theme,
  which only adds a choice to the form. "About" sits below the form, as it
  has nothing to change.
- **Every setting has its own label.** Each setting, a field or a row of
  choices holding one value, has a label or legend of its own above it,
  saying what it sets; settings never share one. Buttons that act on their
  own, like "Export", get a label too, so they don't read as part of the field
  above them. Controls that together make one action, like a filter's rule or
  a dialog's one field, can be labeled for screen readers instead.
- **File buttons say what they do.** When choosing a file and sending it
  are separate steps, the button that picks it says "Choose file" and only
  the one that sends it names the action ("Import", or the form's "Save").
  When picking the file is the whole action, its one button names it.
- **New UI follows the reader's settings.** The settings in `store.Settings`,
  all on the settings page, shape the whole site. Anything new is checked
  against them: hints under Help, item actions through `site.ItemActions`, and so on. When a
  change alters what a setting does, the setting's description on the
  settings page changes with it.
- **Color themes color, CSS themes restyle.** The stylesheet takes every
  color from the color theme's variables (`--paper`, `--ink`, `--primary`
  and the rest), and its corners, shadows and fonts from design variables
  (`--radius`, `--radius-sm`, `--shadow-1` for raised controls, `--shadow-2`
  for floating menus, `--shadow-3` for dialogs, `--shadow-sheet`,
  `--font-body`, `--font-ui`, and `--font-name` for the site's name), whose defaults are the plain look. Anything
  new uses these instead of fixed values: CSS themes rely on them, so
  renaming or dropping one breaks them. A CSS theme (a `Design` in the code)
  is a .css file, named by a UserCSS `==UserStyle==` block, that can restyle
  anything, colors included. Every theme of either kind but "Automatic" can be
  exported from its ⋯ menu: imported ones as they came, a built-in color
  theme as the nearest Base16 scheme, and "Plain" as a file of the variables'
  defaults to start from (`designs/plain.css`). The page loads the color theme, then the
  stylesheet, then the CSS theme.
- **Hover only where there's a pointer.** A `:hover` that changes how
  something looks goes inside `@media (hover: hover)`: phones keep `:hover`
  on whatever a touch started on, even a scroll, so it stays until the next tap.
- **CSS themes stay in their account, and load nothing.** A CSS theme is only
  on its own account's pages, never another's or the admin site's. CSS that
  loads from an address can send the page's contents there, so every page's
  Content-Security-Policy limits images, fonts and stylesheets to the site
  and `data:` URLs; the files themselves aren't searched for it. Pages that
  show secrets (Account, two-factor setup and backup codes, setting a
  password, an email source's address) are `Private`, and leave CSS themes off.
- **The logo is Durandus's P.** The icons are the capital P of Durandus
  118G, upright, and the name in the top bar is set in the same font;
  nothing else uses it. The font is under the SIL Open Font License, kept
  beside it in `internal/reader/site/static`, which both the site and the
  admin site serve without a login. A built-in CSS theme's fonts are kept
  there too, each beside its license, and only that theme uses them: Grenze
  and Pirata One are the "Newspaper" theme's.
- **Names left empty are filled in.** A source saved without a name takes
  its feed's title, and a filter its rule's, as real text that stays until
  edited.
- **Deleting asks first.** Every delete confirms, saying what goes with it,
  wherever its button is. Removing a saved story is an everyday step, not a
  delete, so it doesn't ask.
- **Removed fields aren't kept for old files.** When a setting or field
  leaves the backup format, its JSON field goes too: older files still
  import, with the warning naming the fields it skipped, like any other
  unknown field.
- **Source URLs can hold secrets.** A paid feed's URL may carry a
  subscriber's token or password, so logs name a source by its ID and host,
  never its URL, and fetch errors leave it out. The account's own pages, OPML
  and backups keep it whole, as moving or restoring the feed needs it.
  Messages after a form post go in the next page's address, so they name a
  source without its URL too.
- **Only public addresses are fetched.** Accounts choose what the server
  fetches, so `fetch.New`'s client refuses private addresses, except the
  servers the admin configured (RSSHub, Kill the Newsletter). Anything new
  that fetches an address from a user goes through it.
- **Editions go only to confirmed addresses.** A new address is sent a code
  to type into "Settings", so nobody can have the server email a stranger.
  Anything new that sends to an address from a user confirms it the same way.
- **Wrong two-factor codes make the next one wait.** After 5 in a row, each
  doubles the wait, up to a day, per account or admin rather than per
  browser. It's a wait, not a lock: a right code, a new password or a new
  secret ends it. Every check of a code goes through `twofactor.Limited`.
- **Branches: `main` is releases, `develop` is work.** Commit to `develop`,
  never to `main`. Work that needs several commits goes on a
  `feature/<short-name>` branch cut from `develop`, merged back into
  `develop` when done. The maintainer decides when to release, i.e. merge
  `develop` into `main`.
