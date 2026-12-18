# Security

## Supported versions
Only the latest release gets security fixes. Fixes come in a new release, with
a Security section in [CHANGELOG.md](CHANGELOG.md) saying what was fixed, so
upgrading to it is how you get them.

## Reporting a vulnerability
Please don't open a public issue. Report it privately instead:

- on GitHub, with [Report a vulnerability](https://github.com/spencermiller6/paperwait/security/advisories/new)
  on the repository's Security tab, or
- by email to code@spencermiller.net.

Say what's affected, how to make it happen, and what someone could do with it.
You'll get a reply within 7 days.

## Scope
In scope is Paperwait itself: the account site, the admin site, the admin API,
the CLI and the deploy files in this repository. Not in scope:

- RSSHub and Kill the Newsletter, which are other projects: report problems in
  them to those projects.
- How a server is set up beyond the deploy files, such as its web server, TLS or
  firewall.
