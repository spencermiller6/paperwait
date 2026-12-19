# Changelog

Changes people running or using Paperwait would notice, newest first. Each
release lists what was added, changed, fixed and made more secure, with notes
for upgrading. The format follows [Keep a Changelog](https://keepachangelog.com),
and version numbers follow [Semantic Versioning](https://semver.org).

## [Unreleased]

Paperwait's first release, 1.0.0.

### Added
- Feeds (newspapers) of RSS and Atom sources, each fetched on its own schedule,
  with an edition for every block between two runs, read on the web or sent by
  email.
- Sections, filters and stories per edition for each feed, and color and CSS
  themes and a "Home page" setting for each account.
- Saved stories in folders, with any web page savable from `/add`, a
  bookmarklet or Android's share menu.
- "Find feed", which also asks an RSSHub server, and email sources made with Kill
  the Newsletter.
- Accounts with passwords, two-factor login, backup codes and "Forgot password".
- The admin site and the admin API for managing accounts, and the CLI.
- Backups of one account's setup (`config export` and `config import`), OPML
  import and export, and `paperwait backup FILE`, a copy of the whole database
  made while Paperwait runs.
- Paperwait copies the database before updating it, keeping the newest three
  copies, and won't open a database a newer Paperwait has updated.
- `paperwait version`, and each service logs its version as it starts.
- The order of stories in each section of an edition, under "Settings": drag
  "Matches a prefer filter", "Source order" and "Date" ("Newest first" or
  "Oldest first") into the order you want, and turn each on or off. By default
  it's source order, then newest first, as before.
- "Newspaper", a built-in CSS theme: titles and section names in Pirata One, a
  blackletter, over newspaper rules; text and bold headlines in Grenze; bylines
  in small capitals, justified summaries, a drop cap on an edition's first
  story, and a faint paper grain.

### Changed
- A feed's or source's list of filters groups them by where each one's setting
  comes from, most specific first: set for this source, set for its feed, on by
  default, then the rest. "Filters" groups them into on by default, on for some
  feeds, on for some sources, and not on anywhere, in place of a summary on
  each filter.
- The heading of the section you're reading stays at the top of the window as
  you scroll, below the bar, on every page with sections. The bar no longer has
  a shadow once the page scrolls.
- Sections no longer go inside other sections. Importing OPML or a backup with
  folders inside folders makes a section named for both, like "Tech – Go".
- Editions and emails no longer head each source's stories with its name:
  each story names its source at the start of its meta line, like
  "Up First · Dec 18, 05:00".
- Saving no longer adds a step to the browser's history: after saving a
  filter, Back goes to "Filters", not to the filter as it was. A page that Back
  returns to shows what was just saved.
- A feed's ⋯ menu on "Editions" has "Go to feed", which opens the feed's page,
  and can be pinned like the other actions.
- "Find feed" and its "Use" buttons put the found feed's title in the "Name"
  box as its hint, the name the source takes if it's left empty.
- Buttons at the top of "Feeds", a feed's page and a feed's list of editions
  line up on the left, like every other row of buttons.

### Removed
- The sidebar no longer lists every feed's latest edition under "Editions",
  or every feed under "Feeds". It goes two levels deep at most: the site's
  links, with the sections of the page you're on under its link. Pinned feeds
  are still linked there.
- A source's "Website": nothing showed it. Backups and OPML exports leave it
  out, and importing ignores it.

### Security
- An account without a password can't be logged in to.
- Only public addresses are fetched, besides the RSSHub and Kill the Newsletter
  servers you set.
- After 5 wrong two-factor codes in a row, accounts and admins wait before the
  next, from a minute up to a day, and codes sent all at once count as many.
- A new address for emailed editions has to be confirmed with a code first.
- "Email latest edition" works once every 5 minutes per feed, and "Find feed"
  checks at most 50 of a page's feeds.
- Changing an account's email cancels its password link.
- Only Paperwait's user can read the database.
- Messages leave out source URLs, which can hold tokens.
- Built with Go 1.27.5, which fixes 20 known vulnerabilities in Go 1.27.1.

### Upgrade notes
For a server running a build from before 1.0:
- Deploy as usual: the database is updated when Paperwait starts, which first
  copies it to `paperwait-before-update-DATE.db` beside it. A build from before
  1.0 doesn't refuse a newer database, but doesn't work with it either, so going
  back to one means putting that copy back too.
- Delivery addresses already saved keep working; only new ones need a code.
- A section inside another becomes a section of its own, named for both, like
  "Tech – Go", right after the one it was in. One whose new name is taken
  already gives its sources to the section with that name.
- Custom CSS becomes a CSS theme, and the time zone moves to each account's
  "Settings".
- A JSON backup from before 1.0 imports without its custom CSS and time zone, so
  set those again after restoring one.
- A source on your own network, such as `http://192.168.1.5/feed`, stops being
  fetched.
- An account without a password, such as the `owner` account an earlier upgrade
  made, can't log in until it's given one (`paperwait user passwd EMAIL`).
- Each source's website is deleted. A JSON backup made before this imports
  with a note that its `siteUrl` fields were ignored.
