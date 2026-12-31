package web

import (
	"errors"
	"net/url"
	"strings"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/pim/dav"
	"git.mehdix.org/alborz/web"
)

// placeHost is the host a reader knows a source by; alborz knows its own from -public-url, else from the request.
func placeHost(ctx *web.Context, src dav.Source) string {
	if src.ID != dav.SourceHere {
		return src.URL.Host
	}
	_, host, _ := strings.Cut(ctx.Origin(), "://")
	return host
}

// PlaceLabel says what a place is rather than where: a host name alone tells the reader nothing.
// It is an option's text, which holds no bdi, so the host is isolated by character.
func PlaceLabel(ctx *web.Context, id, host string) string {
	label := ctx.T("place." + id)
	if host == "" {
		return label
	}
	return label + " · \u2066" + host + "\u2069"
}

// Places are where a new collection can go, grouped by account.
func Places(ctx *web.Context, p *dav.Provider) []dav.Group {
	var groups []dav.Group
	for _, s := range ctx.Logins() {
		var places []dav.Collection
		for _, src := range p.Sources(ctx.Request().Context(), s) {
			places = append(places, dav.Collection{Path: src.ID, Name: PlaceLabel(ctx, src.ID, placeHost(ctx, src))})
		}
		groups = append(groups, dav.Group{Account: s.Username(), Collections: places})
	}
	return groups
}

// ReadPlace is the form's chosen account and place, else the account's reachable default, its first source, or Alborz.
func ReadPlace(ctx *web.Context, p *dav.Provider, account string) (string, string) {
	// One field holds both, as the collection picker's does: a place chosen names its account.
	if chosen, place, ok := strings.Cut(ctx.FormValue("place"), "|"); ok && place != "" && ctx.LoginFor(chosen) != nil {
		return chosen, place
	}
	// The account in view is in force; otherwise the session's first would be preselected.
	if scoped := ctx.URLAccount(); scoped != "" {
		account = scoped
	}
	s := ctx.LoginFor(account)
	if s == nil {
		return account, dav.SourceHere
	}
	return account, p.DefaultPlace(ctx.Request().Context(), s)
}

// Preselected is where a new object goes unless the reader chooses: the collection the list is narrowed
// to, else the account in view's first, else the first of all. A new object opens where the reader is.
func Preselected(ctx *web.Context, groups []dav.Group) *dav.Collection {
	for _, only := range narrowedCollections(ctx) {
		for _, g := range groups {
			for i := range g.Collections {
				if g.Collections[i].Path == dav.CanonicalCollectionPath(only) {
					return &g.Collections[i]
				}
			}
		}
	}
	for i := range groups {
		if groups[i].Account == ctx.URLAccount() && len(groups[i].Collections) > 0 {
			return &groups[i].Collections[0]
		}
	}
	if len(groups) > 0 && len(groups[0].Collections) > 0 {
		return &groups[0].Collections[0]
	}
	return &dav.Collection{}
}

// narrowedCollections are the collections in view on the list the reader came from: on the request's own
// address, and on the page the form is asked to return to, which the list's New hands over as next.
func narrowedCollections(ctx *web.Context) []string {
	next := url.Values{}
	if raw := ctx.NextOr(""); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			next = u.Query()
		}
	}
	var out []string
	for _, field := range []string{"book", "cal"} {
		out = append(out, ctx.QueryParams()[field]...)
		out = append(out, next[field]...)
	}
	return out
}

// HandleRefresh asks every signed-in account's server again and lands on list, a route.
func HandleRefresh(p *dav.Provider, list string) func(*web.Context) error {
	return func(ctx *web.Context) error {
		p.Refresh(ctx.Request().Context(), ctx.Logins())
		// The list itself is what was asked for.
		return ctx.QuietRedirect(ctx.NextOr(ctx.URL(list)))
	}
}

// Guarded sends an account with none of the kind to create its first, at the route create, instead of failing.
// Guarded sends a reader to the page that makes what is missing, and carries where they came from,
// so the form's Cancel can take them back there.
func Guarded(none error, create string, h func(*web.Context) error) func(*web.Context) error {
	return func(ctx *web.Context) error {
		if err := h(ctx); !errors.Is(err, none) {
			return err
		}
		next := url.Values{"next": {ctx.Request().URL.RequestURI()}}
		return ctx.FoundRedirect(web.QueryPath(ctx.Path(create), next))
	}
}

// GuardedRoutes applies one missing-resource guard to the common page routes.
func GuardedRoutes(g *web.Group, guard func(func(*web.Context) error) func(*web.Context) error) (get, post, page, download func(string, string, func(*web.Context) error)) {
	route := func(add func(string, string, web.HandlerFunc)) func(string, string, func(*web.Context) error) {
		return func(name, path string, h func(*web.Context) error) { add(name, path, guard(h)) }
	}
	get, post, download = route(g.GET), route(g.POST), route(g.Download)
	page = func(name, path string, h func(*web.Context) error) { get(name, path, h); post(name, path, h) }
	return
}

// GuardedUpload registers both outcomes of a bounded upload through the same guard.
func GuardedUpload(g *web.Group, guard func(func(*web.Context) error) func(*web.Context) error) func(string, string, int64, func(*web.Context) error, func(*web.Context) error) {
	return func(name, path string, limit int64, h, over func(*web.Context) error) {
		g.Upload(name, path, limit, guard(h), guard(over))
	}
}

// Cards put each of the kind's sources among the account's servers.
func Cards(p *dav.Provider, title string, abilities func(dav.Advertised) []web.Ability) func(*web.Context, *web.Servers) error {
	return func(ctx *web.Context, servers *web.Servers) error {
		for _, src := range p.Sources(ctx.Request().Context(), ctx.Login) {
			servers.AddPlace(src.ID, placeHost(ctx, src))
			// This alborz tells other clients how to reach it instead; HereCard is its card.
			if src.ID != dav.SourceHere {
				servers.Cards = append(servers.Cards, card(ctx, p, servers, title, src, abilities))
			}
		}
		return nil
	}
}

func card(ctx *web.Context, p *dav.Provider, servers *web.Servers, title string, src dav.Source, abilities func(dav.Advertised) []web.Ability) web.ServerCard {
	host := src.URL.Host
	card := web.ServerCard{Group: web.ServerDAV, Title: ctx.T(title), Host: host, Source: src.Origin, Record: src.Record}
	if servers.Showing == web.ServerDAV {
		endpoint, _ := url.Parse(src.Endpoint())
		found, err := dav.Describe(ctx.Request().Context(), p.HTTPClient(ctx.Request().Context(), ctx.Login), endpoint)
		// An unreachable server is said on the page, not failed over, with why in the reader's words.
		if err != nil {
			why := err.Error()
			if down, ok := errors.AsType[alborz.UpstreamError](err); ok {
				ctx.Logger().Printf("servers: %v", err)
				why = "—"
				if down.Why() != "" {
					why = ctx.T("upstream." + down.Why())
				}
			}
			card.Rows = []map[string]any{
				{"label": ctx.T("settings.serverhost"), "value": host},
				{"label": ctx.T("settings.serverunreachable"), "value": why},
			}
		} else {
			card.Rows = []map[string]any{
				{"label": ctx.T("settings.serverhost"), "value": host},
				{"label": ctx.T("settings.serversource"), "value": card.SourceText(ctx.T)},
				{"label": ctx.T("settings.serversoftware"), "value": found.Software},
				{"label": ctx.T("settings.davcompliance"), "value": strings.Join(found.Compliance, ", ")},
			}
			card.Abilities = abilities(found)
		}
	}
	return card
}

// HereCard puts the collections kept here among the account's servers.
func HereCard(ctx *web.Context, servers *web.Servers) error {
	servers.Cards = append(servers.Cards, web.ServerCard{
		Group: web.ServerDAV, Title: ctx.T("settings.davhere"), Source: "servers.onalborz",
		Rows: []map[string]any{
			{"label": ctx.T("settings.davhereaddress"), "value": ctx.Origin() + ctx.Path("dav.collections")},
			{"label": ctx.T("settings.davhereuser"), "value": ctx.Login.Username()},
		},
	})
	return nil
}

// RailInvitations are a section's open invitations and the route of the collection page their answers post under.
type RailInvitations struct {
	Collection string
	Items      []dav.Invitation
}

// Invitations are the open invitations the section's rail offers, answered under the collection route; nil for none.
func Invitations(ctx *web.Context, p *dav.Provider, collection string) (*RailInvitations, error) {
	items, err := p.Invitations(ctx.Logins())
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return &RailInvitations{Collection: collection, Items: items}, nil
}
