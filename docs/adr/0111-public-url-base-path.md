# ADR 111: A public URL may carry a base path

Status: accepted. Amends ADR 98.

## Context

`-public-url` named scheme://host[:port] only: alborz answered at the root of
its host, and `ParsePublicURL` refused a path. Hosting the application beside
other material under one host — a site with the application at `/app/` — needs
every route, asset, worker scope, manifest address and cookie below one path
prefix, without a reverse proxy rewriting paths or a second host.

## Decision

1. `ParsePublicURL` MUST accept an optional path (`scheme://host[:port][/path]`)
   and MUST refuse a query, a fragment or an opaque form. A trailing slash is
   trimmed.
2. `Server.Base()` MUST be the path of the public URL, empty at the root, and
   MUST NOT be changed after the routes are mounted.
3. Mounting MUST put every page and event route group below the base, so a
   route address the router emits (`web/router.go` `Path`, and everything
   built on it: template `url`, asset URLs, the manifest's `start_url` and
   `scope`, protocol handlers) carries the prefix by construction.
4. The DAV server (`store.Prefix`), its `/.well-known/caldav` and
   `/.well-known/carddav` discovery addresses, and published calendar feeds
   (`store.PublicPrefix`) MUST stay at the host root: their address space is
   fixed by RFC 6764, RFC 4791 and RFC 6352, and clients find them there.
5. The host's root, when a base is set, MUST redirect to the base path.
6. Cookies MAY keep `Path=/`: a cookie is host-scoped and a subpath does not
   weaken the SameSite and Secure attributes.
7. Handlers MUST read the request path as served: with the prefix, so a path
   echoed back (list state, account switches) stays within the base.

## Consequences

- One binary serves a site and the application from one host with no path
  rewriting in any proxy.
- Absolute page addresses built outside the router (`ctx.Origin()` plus a
  page path) still name the host root and MUST append the base where a
  published address needs it.
- The path prefix travels in the public URL alone; no separate base flag
  exists to drift out of step with it.
- A proxy MUST forward the public URL's path unchanged. Alborz does not read
  a path from `X-Forwarded-Prefix`: the addresses built without a request
  (push notifications, calendar reminders) could not carry it, so a trusted
  proxy whose header names another prefix is refused rather than half-served.
- First-run prefill still comes from the browser's origin, which never names
  a path, so setup behind a proxy offers the host's root and the operator
  types the base themselves.
- DAV and published-feed addresses keep the host root, so a deployment whose
  neighbouring site already owns `/alborz/dav` or `/pub/` cannot use it.

## References

- `setup.go` `ParsePublicURL`; `web/server.go` `Base`, `Handler`
- `cmd/alborz/app/routes.go` `Mount`
- ADR 98: first-run mail setup (the public address question)
- `pim/store/paths.go` (`Prefix`), `pim/store/public.go` (`PublicPrefix`),
  `pim/web/owndav.go` (`serveOwn`)
