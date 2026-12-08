# SYNOPSIS

    alborz [options...] [upstream servers...]

# DESCRIPTION

alborz is a simple and extensible webmail. It offers a web interface for IMAP,
SMTP and other upstream servers.

Start without upstream arguments to use first-run setup:

    alborz -data-dir /var/lib/alborz

If no provider is configured, Alborz generates a login key in
`alborz/config.toml` (inside the OS user configuration directory, or the file
named by `-config` / `LBRZ_CONFIG`) and prints a `/setup` URL and one-time
setup code to the console. `/setup` discovers and verifies TLS IMAP/SMTP
endpoints (plus optional DAV/Sieve URLs) for one or more domains without asking
for a mail password, writes them to `config.toml`, and opens sign-in. Reopening
`/setup` before finishing discards unsaved domains. Later changes use
`config.toml`, environment variables, or CLI arguments (environment overrides
CLI, then file, then defaults). Keep the configuration file and data directory
across deployments.

To configure a provider directly, specify a domain name:

    alborz example.org

This assumes SRV DNS records are properly set up (see [RFC 6186]).

Alternatively, one or more upstream server URLs can be specified:

    alborz imaps://mail.example.org:993 smtps://mail.example.org:465

Such URLs configure one provider: any login is accepted and the username is
passed to it as typed, so a username without a domain signs in too. The two
forms may be combined — a domain's logins go to that domain's own servers,
and every other address goes to the provider.

The following URL schemes are supported:

* `imaps` (IMAP with TLS), `imap` (IMAP with STARTTLS), `imap+insecure`
  (plain IMAP)
* `smtps` (SMTP with TLS), `smtp` (SMTP with STARTTLS), `smtp+insecure`
  (plain SMTP)
* `sieve` (ManageSieve with STARTTLS, port 4190 by default),
  `sieve+insecure` (plain ManageSieve)
* `https` (CardDAV and CalDAV over HTTPS), `http+insecure` (CardDAV and CalDAV
  over plain HTTP)
* `carddavs` (CardDAV over HTTPS), `carddav+insecure` (CardDAV over plain HTTP)
* `caldavs` (CalDAV over HTTPS), `caldav+insecure` (CalDAV over plain HTTP)
* `poppassd` (a poppassd password server over TCP, port 106 by default),
  `poppassd+unix` (the same on a Unix socket, `poppassd+unix:///run/poppassd.sock`);
  `?user=local` sends the address's local part as the user name. With one,
  Settings offers a password change for the domain's accounts. poppassd is
  plain text, so a `poppassd` host other than `localhost` or a loopback
  address is refused at startup.

# OPTIONS

**-addr**: listening address (default: ":1323"). A connection has 10 seconds
to send a request's headers and is closed after 3 minutes without a request;
a request body and a response have no time limit.

**-pprof**: loopback address, such as `localhost:6060`, serving Go's profiles
under `/debug/pprof/` (default: unset, none served). Any other address is
refused: a heap profile holds passwords and mail.

**-debug**: enable debug logs, print IMAP network activity, and read
templates and assets from `./templates`

**-private-services**: let an account name a calendar or contacts server on
plain HTTP or a private address

**-trusted-proxy**: comma-separated addresses or CIDR ranges of the proxies in
front of alborz, whose `X-Forwarded-For` names the reader and
`X-Forwarded-Proto` the scheme; required behind a TLS-terminating proxy for
Secure cookies (default: unset, the connection's own address and scheme)

**-public-url**: where readers reach alborz, such as
`https://mail.example.org`, used for links in mail, addresses shown to other
clients and passkey origin validation; scheme and host only. Can also be given as `LBRZ_PUBLIC_URL`
(default: unset, each request's own)

**-login-key**: key sealing what alborz keeps: remembered
logins, settings, the calendars and address books kept here, and the cache. Can also be given as the `LBRZ_LOGIN_KEY`
environment variable, which keeps it out of the process list. A fresh
installation generates and saves a key in its configuration file.

**-cache**: keep what the servers answered in the user cache directory
(`$XDG_CACHE_HOME/alborz` or the platform's equivalent), so pages open without
asking again (default: true); `-cache=false` asks every time and keeps nothing

**-data-dir**: directory holding `alborz.db` and an optional `custom.css`;
it must exist (default: the working
directory)

**-project-url**: where the footer's project name links (default: unset, the
name is printed as text)

**-error-prefix**: prefix leading the lines alborz failed at. It must lead the
line for a supervisor reading a log level to see it; `<3> ` is the syslog level
for an error, which a journal raises to priority 3. Can also be given as
`LBRZ_ERROR_PREFIX` (default: unset, plain lines)

**-motd**: directory of message-of-the-day collections, one `.toml` file per
language in the format of `addons/motd/example.toml`, offered as a status bar
segment; a directory alborz cannot read stops it starting (default: unset, no
segment)

**-weather-stations**, **-weather-forecasts**: where the weather segment asks:
DWD's MOSMIX station catalogue and the directory of its MOSMIX_L single-station
forecasts (default: DWD's public services)

**-weather-places**: a Nominatim server finding the weather segment's places by
name, such as `https://nominatim.openstreetmap.org/`; the weather page names it
above its search (default: unset, the search looks up stations in DWD's
catalogue and asks no other service)

**-weather-places-policy**: the usage policy of the **-weather-places** server,
linked above the search (default: unset, no link)

**-h**, **--help**: show help message and exit

# SIGNALS

**SIGUSR1**: reloads templates and `custom.css`

**SIGINT**, **SIGTERM**: stop, giving requests in flight up to five seconds

# LOGIN-KEY

32 random bytes in base64; generate one with `openssl rand -base64 32`.
What alborz seals under a key opens only with that key. Each file it keeps
records the key it was sealed under, and alborz refuses to start on a file
another key sealed; restore the key, or move the file aside. A file written
before alborz sealed with AES-256-GCM, in the Fernet format, is refused the
same way.

[RFC 6186]: https://tools.ietf.org/html/rfc6186
