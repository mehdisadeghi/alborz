package dav

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/memo"
	"git.mehdix.org/alborz/pim/store"
)

// Kind tells a CalDAV provider from a CardDAV one.
type Kind struct {
	// Name is the plugin's, for the log; Label is what a reader calls the service.
	Name, Label string
	// Schemes are the explicit upstream schemes, secure and plain.
	Schemes [2]string
	// Poll is how often a collection, and an account's list of them, is asked whether it changed, since
	// CalDAV and CardDAV push nothing.
	Poll time.Duration
	// Discover finds the service's URL for a domain by its SRV record.
	Discover func(ctx context.Context, domain string) (string, error)
	// Own is the server an account names for itself, empty when none.
	Own func(Services) string
	// Holds is the kind's collections among those kept here.
	Holds store.Kind
	// FindHome is the home set behind a source's endpoint, asked through the kind's own client.
	FindHome func(ctx context.Context, client *http.Client, endpoint string) (string, error)
	// List reads the kind's collections out of the homes.
	List func(ctx context.Context, client *http.Client, base *url.URL, homes []Home) ([]Collection, []error)
	// Make makes a collection at path; an address book gets no components.
	Make func(ctx context.Context, client *http.Client, base *url.URL, path, name, color string, components []string) error
	// Change renames and recolours the collection at path; a nil name or color stays as it is.
	Change func(ctx context.Context, client *http.Client, base *url.URL, path string, name, color *string) error
	// Unnamed is the address of a new collection whose name gives none.
	Unnamed string
}

// The load is detached from its requester, so only its own deadline stops a hung server wedging every waiter.
const discoveryTimeout = 30 * time.Second

// base is where every client starts; the transport routes a path by its marker, never by this host,
// which never resolves (RFC 2606).
var base = &url.URL{Scheme: "http", Host: alborz.AppName + ".invalid", Path: "/"}

// Base is the URL a client of any account's collections is made with.
func Base() *url.URL {
	u := *base
	return &u
}

// WarmBudget bounds a sign-in's background fetch of an account's first pages.
const WarmBudget = 30 * time.Second

// Provider is one DAV service across the served domains.
type Provider struct {
	Kind Kind
	urls map[string]*url.URL
	// found is, per domain, the SRV record its endpoint came from; none where the deployment named it.
	found map[string]string
	// hosts is, per domain, a DAV server on the mail host that is not the domain's own (ADR 28).
	// Startup probes fill it after NewProvider returns; sourcesMu guards the writes.
	hosts     map[string]Source
	sourcesMu sync.Mutex
	// discovery closes when the domain's bounded mail-host probe has finished.
	discovery map[string]<-chan struct{}
	// instance is this alborz's name; selves holds, per domain server, whether it is this alborz.
	instance string
	selves   sync.Map
	// mirror is nil with caching off.
	mirror *Mirror
	// trusted reaches the servers the deployment names or finds; named reaches the ones an account's settings
	// name, which without -private-services (private) stay on the public internet at every hop.
	trusted, named http.RoundTripper
	private        bool
	// here is this alborz as a source, which local answers in-process; announced is here's address with
	// -public-url set, and holds per account whether it was last listed in PeersKey (ADR 104).
	here      Source
	address   string
	announced sync.Map
	local     http.Handler
	Store     *store.Store
	// troubles holds, per account, what its servers answered when last asked for homes, when not a home.
	troubles sync.Map
	// found per username; see Collections.
	collections *memo.Memo[[]Collection]

	// log says what failed in the background; debug logs upstream DAV traffic in debug mode.
	log, debug *log.Logger
}

// NewProvider resolves the service for every served domain by DNS alone; probes run in the background.
func NewProvider(srv *alborz.Server, st *store.Store, kind Kind) (*Provider, error) {
	urls := make(map[string]*url.URL)
	found := make(map[string]string)
	hosts := make(map[string]Source)
	// Each lookup can wait out a resolver's timeout, so all run at once.
	domains := srv.Domains()
	type result struct {
		u      *url.URL
		record string
		err    error
	}
	results := make([]result, len(domains))
	var wg sync.WaitGroup
	for i, domain := range domains {
		wg.Go(func() {
			u, record, err := domainURL(srv, kind, domain)
			results[i] = result{u, record, err}
		})
	}
	wg.Wait()
	for i, domain := range domains {
		r := results[i]
		if r.err != nil {
			return nil, r.err
		}
		if r.u != nil {
			urls[domain] = r.u
		}
		if r.record != "" {
			found[domain] = r.record
		}
	}
	var p *Provider
	var mirror *Mirror
	if srv.Options.Cache {
		m, err := OpenMirror(srv.Options.CacheDir, kind, srv.LoginKey, srv.Keys, func(account string) { p.Forget(account) })
		if err != nil {
			return nil, err
		}
		mirror = m
		srv.Sealers = append(srv.Sealers, alborz.Sealer{Reseal: m.Reseal, Drop: m.Drop})
		srv.Schedule.Add(tick, m.round)
		srv.Schedule.Add(tick, func(ctx context.Context, _ time.Time) { p.Follow(ctx, srv.Logins()) })
	}
	here, err := hereSource(srv.PublicURL)
	if err != nil {
		return nil, err
	}
	p = &Provider{Kind: kind, urls: urls, found: found, hosts: hosts, mirror: mirror,
		discovery:   make(map[string]<-chan struct{}, len(domains)),
		collections: memo.NewBackground[[]Collection](srv.Options.CacheFor(kind.Poll))}
	p.trusted, p.named, p.private = srv.Outgoing.Trusted, srv.Outgoing.Trusted, srv.Options.PrivateServices
	if !p.private {
		p.named = srv.Outgoing.Guarded
	}
	p.here, p.local, p.Store = here, st.Handler(), st
	if srv.PublicURL != nil {
		p.address = here.URL.String()
	}
	st.OnChange(func(accounts []string) {
		for _, account := range accounts {
			p.Forget(account)
		}
	})
	p.instance, p.log = srv.Instance, srv.Logger()
	if srv.Options.Debug {
		p.debug = srv.Logger()
	}
	srv.OnAccountGone = append(srv.OnAccountGone, func(username string) {
		p.mirror.Forget(username)
		p.Forget(username)
		p.troubles.Delete(username)
	})
	srv.OnClose = append(srv.OnClose, p.Close)

	// Register the pending discovery before login can start reading collections.
	probe := func(domain string, resolve bool) {
		done := make(chan struct{})
		p.sourcesMu.Lock()
		p.discovery[domain] = done
		p.sourcesMu.Unlock()
		go func() {
			defer close(done)
			if resolve {
				u, record, err := domainURL(srv, kind, domain)
				if err != nil {
					srv.Logger().Printf("%s: discover %s: %v", kind.Name, domain, err)
					return
				}
				p.sourcesMu.Lock()
				if u != nil {
					p.urls[domain] = u
				}
				p.found[domain] = record
				p.sourcesMu.Unlock()
			}
			p.sourcesMu.Lock()
			u := p.urls[domain]
			p.sourcesMu.Unlock()
			if u != nil {
				go func() {
					if err := SanityCheckURL(srv.Outgoing.Trusted, u); err != nil {
						srv.Logger().Printf("Warning: %s: domain %q: %s server %q not reachable: %v", kind.Name, domain, kind.Label, u, err)
					}
				}()
			}
			if srv.ServiceDisabled(domain, kind.Name) {
				return
			}
			if h, ok := OnMailHost(srv.Outgoing.Trusted, srv.UpstreamsFor(domain).IMAP, kind.Name, srv.Instance); ok && (u == nil || h.Host != u.Host) {
				if srv.Options.Debug {
					srv.Logger().Printf("Domain %q: %s server on the mail host: %v", domain, kind.Label, h)
				}
				p.sourcesMu.Lock()
				p.hosts[domain] = Source{ID: SourceHost, URL: h, Origin: "servers.frommailhost", Record: h.String()}
				p.sourcesMu.Unlock()
			}
		}()
	}
	for _, domain := range domains {
		probe(domain, false)
	}
	srv.OnSetup = append(srv.OnSetup, func() {
		for _, domain := range srv.Domains() {
			probe(domain, true)
		}
	})
	return p, nil
}

// hereSource is this alborz at its public address, else at its machine's name: either tells it
// from another alborz whose collections an account's shared settings may name.
func hereSource(public *url.URL) (Source, error) {
	u := &url.URL{Scheme: base.Scheme, Path: store.Prefix + "/"}
	if public != nil {
		u.Scheme, u.Host = public.Scheme, public.Host
	} else {
		host, err := os.Hostname()
		if err != nil {
			return Source{}, fmt.Errorf("without -public-url alborz names its collections by the machine's name: %w", err)
		}
		u.Host = strings.ToLower(host)
	}
	return Source{ID: SourceHere, URL: u, Origin: "servers.onalborz"}, nil
}

// The sources an account's collections come from (ADR 28).
const (
	SourceDomain = "domain"
	SourceHost   = "host"
	SourceOwn    = "own"
	SourcePeer   = "peer"
	SourceHere   = "here"
)

// PeersKey is the account's setting listing the DAV addresses of the alborz instances that keep its
// collections, at most maxPeers, newest first (ADR 104).
const (
	PeersKey = "dav.peers"
	maxPeers = 8
)

// errUnchanged leaves PeersKey unwritten when it lists this alborz as it should.
var errUnchanged = errors.New("dav: peers unchanged")

// Source is one DAV server an account's collections can be on.
type Source struct {
	ID  string
	URL *url.URL
	// Origin is how alborz came to it, a translation key; Record the SRV record or answering address.
	Origin, Record string
	// Named is the source that takes the account's own server credentials (ADR 5, 22); the rest take the mail login.
	Named bool
}

// Endpoint is where a client for the source starts.
func (s Source) Endpoint() string {
	return (&url.URL{Scheme: base.Scheme, Host: base.Host, Path: s.mark(s.URL.Path)}).String()
}

// marker begins every path alborz holds: the server's host, so paths of two servers never meet (ADR 28).
func marker(host string) string { return "/@" + host }

// mark is a path on the source as alborz holds it.
func (s Source) mark(p string) string { return marker(s.URL.Host) + p }

// held reads a path on this alborz as the store holds it: the collection, and the home it is reached through.
func (s Source) held(p string) (store.Ref, string, bool) {
	rest, ok := strings.CutPrefix(p, marker(s.URL.Host))
	if !ok || s.ID != SourceHere {
		return store.Ref{}, "", false
	}
	return store.Held(rest)
}

// route is the source a marked path is on, and the path there: the host picks, the longest base path
// settles two sources on one host, and a path under neither goes to the first.
func route(sources []Source, p string) (Source, string, error) {
	rest, ok := strings.CutPrefix(p, "/@")
	if !ok {
		return Source{}, "", fmt.Errorf("dav: %q names no server", p)
	}
	host, rest, _ := strings.Cut(rest, "/")
	rest = "/" + rest
	var found Source
	longest := -1
	for _, s := range sources {
		if s.URL.Host != host {
			continue
		}
		n := 0
		if strings.HasPrefix(rest, s.URL.Path) {
			n = len(s.URL.Path)
		}
		if n > longest {
			found, longest = s, n
		}
	}
	if longest < 0 {
		return Source{}, "", fmt.Errorf("dav: %s is none of this account's servers", host)
	}
	return found, rest, nil
}

// Address is where a path alborz holds is on its server, as another client reaches it.
func (p *Provider) Address(ctx context.Context, login *alborz.Login, held string) (string, error) {
	src, rest, err := route(p.Sources(ctx, login), held)
	if err != nil {
		return "", err
	}
	return (&url.URL{Scheme: src.URL.Scheme, Host: src.URL.Host, Path: rest}).String(), nil
}

// SourceOf is the source a path alborz holds is on.
func (p *Provider) SourceOf(ctx context.Context, login *alborz.Login, held string) (Source, error) {
	src, _, err := route(p.Sources(ctx, login), held)
	return src, err
}

// isHere says whether the server at u, reached as an account-named one when named, is this alborz. It is
// asked once, on first use rather than at start: a request is being served by then, so this alborz answers.
func (p *Provider) isHere(named bool, u *url.URL) bool {
	rt := p.trusted
	if named {
		rt = p.named
	}
	key := struct {
		named bool
		u     string
	}{named, u.String()}
	once, _ := p.selves.LoadOrStore(key, sync.OnceValue(func() bool { return answersAs(rt, u, p.instance) }))
	return once.(func() bool)()
}

// Sources are the account's DAV servers, each once: its own, its domain's, its mail host's, other alborz
// instances it keeps collections on, and this alborz.
func (p *Provider) Sources(ctx context.Context, login *alborz.Login) []Source {
	var out []Source
	if services, err := LoadServices(ctx, login.Store()); err == nil {
		if own := p.Kind.Own(services); own != "" {
			// Named on another instance, it may be this alborz, which is here already.
			if u, err := url.Parse(own); err == nil && !p.isHere(true, u) {
				out = append(out, Source{ID: SourceOwn, URL: u, Origin: "servers.fromaccount", Named: true})
			}
		}
	}
	domain := login.Domain()
	p.sourcesMu.Lock()
	u, ok := p.urls[domain]
	if !ok {
		domain = ""
		u, ok = p.urls[""]
	}
	record := p.found[domain]
	p.sourcesMu.Unlock()
	if ok && !p.isHere(false, u) {
		origin := "servers.fromconfig"
		if record != "" {
			origin = "servers.fromsrv"
		}
		out = append(out, Source{ID: SourceDomain, URL: u, Origin: origin, Record: record})
	}
	p.sourcesMu.Lock()
	h, ok := p.hosts[login.Domain()]
	if _, explicit := p.discovery[login.Domain()]; !ok && !explicit {
		h, ok = p.hosts[""]
	}
	p.sourcesMu.Unlock()
	if ok {
		out = append(out, h)
	}
	// A named server that is the domain's or mail host's is that source; one host may serve two servers under two paths.
	same := func(own, other Source) bool {
		if other.ID == SourceHost {
			return own.URL.Host == other.URL.Host
		}
		return own.URL.Scheme == other.URL.Scheme && own.URL.Host == other.URL.Host &&
			strings.TrimSuffix(own.URL.Path, "/") == strings.TrimSuffix(other.URL.Path, "/")
	}
	for i := 1; i < len(out); i++ {
		if out[0].ID == SourceOwn && same(out[0], out[i]) {
			out[i].Named = true
			out = out[1:]
			break
		}
	}
	if !slices.ContainsFunc(out, func(s Source) bool { return s.Named }) {
		for i := range out {
			out[i].Named = out[i].ID == SourceDomain
		}
	}
	return append(p.peers(ctx, login, out), p.here)
}

// peers adds to sources the other alborz instances the account's setting lists, held to an account-named
// server's rules (ADR 22), each once and on a host none of sources is on.
func (p *Provider) peers(ctx context.Context, login *alborz.Login, sources []Source) []Source {
	var listed []string
	if err := login.Store().Get(ctx, PeersKey, &listed); err != nil {
		return sources
	}
	for _, raw := range listed[:min(len(listed), maxPeers)] {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.Scheme != "https" && (!p.private || u.Scheme != "http") {
			continue
		}
		taken := slices.ContainsFunc(sources, func(s Source) bool { return s.URL.Host == u.Host })
		if taken || u.Host == p.here.URL.Host || p.isHere(true, u) {
			continue
		}
		sources = append(sources, Source{ID: SourcePeer, URL: u, Origin: "servers.frompeer"})
	}
	return sources
}

// announce lists this alborz in the account's PeersKey while the account keeps a collection here, and
// takes it out when it keeps none; each change is written once per process (ADR 104).
func (p *Provider) announce(ctx context.Context, login *alborz.Login) {
	// Kept off the mail server, the list would reach no other instance.
	if settings, ok := login.Store().(alborz.Settings); p.address == "" || !ok || !settings.OnServer() {
		return
	}
	keeps, err := p.Store.Keeps(login.Username())
	if err != nil {
		p.log.Printf("%s: announce %s: %v", p.Kind.Name, login.Username(), err)
		return
	}
	account := strings.ToLower(login.Username())
	if was, ok := p.announced.Load(account); ok && was == keeps {
		return
	}
	var listed []string
	err = login.Update(ctx, PeersKey, &listed, func() error {
		if slices.Contains(listed, p.address) == keeps {
			return errUnchanged
		}
		listed = slices.DeleteFunc(listed, func(a string) bool { return a == p.address })
		if keeps {
			listed = slices.Insert(listed, 0, p.address)
			listed = listed[:min(len(listed), maxPeers)]
		}
		return nil
	})
	if err != nil && err != errUnchanged {
		p.log.Printf("%s: announce %s: %v", p.Kind.Name, login.Username(), err)
		return
	}
	p.announced.Store(account, keeps)
}

// Home is one place an account's collections of the kind are listed.
type Home struct {
	Path   string
	Source Source
}

// homes are each source's home set; a source that does not answer is left out and said so.
func (p *Provider) homes(ctx context.Context, login *alborz.Login) []Home {
	var homes []Home
	var failed []error
	for _, s := range p.Sources(ctx, login) {
		home, err := p.Kind.FindHome(ctx, p.HTTPClient(ctx, login), s.Endpoint())
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", s.URL.Host, err))
			continue
		}
		homes = append(homes, Home{Path: home, Source: s})
	}
	p.troubles.Store(login.Username(), failed)
	return homes
}

// Collections is the account's list of the kind, kept for the kind's poll and in step by Follow.
func (p *Provider) Collections(ctx context.Context, login *alborz.Login) ([]Collection, error) {
	if err := p.awaitDiscovery(ctx, login.Domain()); err != nil {
		return nil, err
	}
	// A listing missing a server is kept but asked again after the retry delay, or the failure would stay
	// until restart; a server that throttled a probe says when, and the memo serves stale until then.
	defer func() {
		if len(p.Troubles(login.Username())) > 0 {
			p.collections.Retry(strings.ToLower(login.Username()), nextRetry(p.Troubles(login.Username())))
		}
	}()
	return p.collections.Get(strings.ToLower(login.Username()), p.listing(ctx, login))
}

// listing asks the account's servers for its list; the load outlives the request that starts it.
func (p *Provider) listing(ctx context.Context, login *alborz.Login) func() ([]Collection, error) {
	return func() ([]Collection, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discoveryTimeout)
		defer cancel()

		p.announce(ctx, login)
		homes := p.homes(ctx, login)
		infos, failed := p.Kind.List(ctx, p.HTTPClient(ctx, login), Base(), homes)
		if err := p.Settle(login.Username(), homes, failed); err != nil {
			return nil, fmt.Errorf("failed to list the %s collections: %v", p.Kind.Label, err)
		}
		for i := range infos {
			infos[i].Public = infos[i].Here && p.Published(infos[i].Path)
			infos[i].SharedWith = p.SharedWith(infos[i].Path)
			infos[i].Feed = p.Feed(login.Username(), infos[i].Path)
		}
		return infos, nil
	}
}

// Follow lists again, behind no request, each login's account whose list was read and has gone stale:
// nothing else tells of a collection another client made or restored.
func (p *Provider) Follow(ctx context.Context, logins []*alborz.Login) {
	for _, login := range logins {
		account := strings.ToLower(login.Username())
		// A server that throttled the last listing said when to ask again.
		if !p.collections.Held(account) || time.Now().Before(nextRetry(p.Troubles(login.Username()))) {
			continue
		}
		p.collections.Warm(account, p.listing(alborz.Background(ctx), login))
	}
}

// A first page must not cache an empty list while its server is still being found.
func (p *Provider) awaitDiscovery(ctx context.Context, domain string) error {
	p.sourcesMu.Lock()
	done, ok := p.discovery[domain]
	if !ok {
		done = p.discovery[""]
	}
	p.sourcesMu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Forget drops the account's found list, for a change the next page has to show. The store names
// accounts in lower case, so the list is kept by that name.
func (p *Provider) Forget(username string) { p.collections.Forget(strings.ToLower(username)) }

// Opened is the login's client of the kind with the account's collections.
func Opened[C any](ctx context.Context, p *Provider, login *alborz.Login, client func(context.Context, *alborz.Login) (C, error)) (C, []Collection, error) {
	c, err := client(ctx, login)
	if err != nil {
		return c, nil, err
	}
	infos, err := p.Collections(ctx, login)
	return c, infos, err
}

// Create adds a collection to the account's home on place and forgets the found list.
func (p *Provider) Create(ctx context.Context, login *alborz.Login, name, color, place string, components []string) (string, error) {
	infos, err := p.Collections(ctx, login)
	if err != nil {
		return "", err
	}
	if NameTaken(name, place, infos) {
		return "", ErrNameTaken
	}
	home, err := HomeFor(p.homes(ctx, login), place)
	if err != nil {
		return "", p.placeDown(ctx, login, place, err)
	}
	client := p.HTTPClient(ctx, login)
	path, err := CreateCollection(ctx, home, name, p.Kind.Unnamed, func(ctx context.Context, path string) error {
		return p.Kind.Make(ctx, client, Base(), path, name, color, components)
	})
	if err != nil {
		return "", err
	}
	p.Forget(login.Username())
	return path, nil
}

// Group is one account's collections, for a form's destination.
type Group struct {
	Account     string
	Collections []Collection
}

// Places says the account's collections are in more than one place, so a picker names each one's.
func (g Group) Places() bool {
	first := ""
	for _, c := range g.Collections {
		// A destination yet to be made is on no source.
		if c.Source == "" {
			continue
		}
		place := c.Source + "/" + c.Host
		if first != "" && place != first {
			return true
		}
		first = place
	}
	return false
}

// DefaultPlace is where the account's new collections go unless the reader picks another.
func (p *Provider) DefaultPlace(ctx context.Context, s *alborz.Login) string {
	sources := p.Sources(ctx, s)
	if services, err := LoadServices(ctx, s.Store()); err == nil && services.Default != "" {
		for _, src := range sources {
			if src.ID == services.Default {
				return src.ID
			}
		}
	}
	return sources[0].ID
}

// ErrPlaceDown refuses a new collection whose place has no home; any other home would be unasked for.
var ErrPlaceDown = errors.New("the place asked for has no home")

// placeDown is err with what kept the place's server from naming a home, where that was its silence.
func (p *Provider) placeDown(ctx context.Context, login *alborz.Login, place string, err error) error {
	for _, src := range p.Sources(ctx, login) {
		if src.ID != place {
			continue
		}
		for _, trouble := range p.Troubles(login.Username()) {
			if down, ok := errors.AsType[alborz.UpstreamError](trouble); ok && down.Host == src.URL.Host {
				return fmt.Errorf("%w: %w", err, down)
			}
		}
	}
	return err
}

// HomeFor is the home on the place asked for.
func HomeFor(homes []Home, place string) (string, error) {
	for _, home := range homes {
		if home.Source.ID == place {
			return home.Path, nil
		}
	}
	return "", ErrPlaceDown
}

// Settle errors when no home answered, and otherwise records the failed ones as troubles.
func (p *Provider) Settle(username string, homes []Home, failed []error) error {
	if len(failed) > 0 && len(failed) == len(homes) {
		return failed[0]
	}
	if len(failed) > 0 {
		p.troubles.Store(username, slices.Concat(p.Troubles(username), failed))
	}
	return nil
}

// Troubles are what kept each of the account's servers out of its last listing.
func (p *Provider) Troubles(username string) []error {
	failed, _ := p.troubles.Load(username)
	troubles, _ := failed.([]error)
	return troubles
}

// nextRetry is when the soonest throttled trouble asks to be probed again; zero when none does.
func nextRetry(troubles []error) time.Time {
	var at time.Time
	for _, err := range troubles {
		var t *ThrottledError
		if !errors.As(err, &t) {
			continue
		}
		if r := t.RetryAfter(); !r.IsZero() && (at.IsZero() || r.Before(at)) {
			at = r
		}
	}
	return at
}

// HTTPClient talks to the login's server through the mirror, with the account's credentials.
func (p *Provider) HTTPClient(ctx context.Context, login *alborz.Login) *http.Client {
	return httpClient(ctx, p, login)
}

// Stamp marks the copy the login reads of a collection, and differs once the copy has changed: the ctag
// of one kept here, the mirror's count of changes to a remote one as the principal reading it. It is
// false where there is no copy and every read asks the server.
func (p *Provider) Stamp(ctx context.Context, login *alborz.Login, coll string) (string, bool) {
	if ref, _, here := p.here.held(coll); here {
		c, err := p.Store.Collection(ref)
		if err != nil {
			return "", false
		}
		return strconv.FormatUint(c.CTag, 10), true
	}
	who, err := principal(ctx, login)
	if err != nil {
		return "", false
	}
	count, held := p.mirror.stamp(ctx, who, p.router(p.Sources(ctx, login), login), coll)
	return who.Name + "\x00" + strconv.FormatUint(count, 10), held
}

// CountObjects counts a collection's objects.
func (p *Provider) CountObjects(ctx context.Context, login *alborz.Login, coll string) (int, error) {
	return CountObjects(ctx, p.HTTPClient(ctx, login), Base(), coll)
}

// Refresh asks each login's servers again.
func (p *Provider) Refresh(ctx context.Context, logins []*alborz.Login) {
	for _, s := range logins {
		p.Forget(s.Username())
		who, err := principal(ctx, s)
		if err == nil {
			err = p.mirror.Refresh(ctx, who, p.router(p.Sources(ctx, s), s))
		}
		if err != nil {
			p.log.Printf("%s: refresh %s: %v", p.Kind.Name, s.Username(), err)
		}
	}
}

// Warm fetches an account's first pages behind a sign-in so they open from the mirror, within WarmBudget.
func (p *Provider) Warm(s *alborz.Login, fetch func(context.Context) error) {
	if p.mirror == nil {
		return
	}
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), WarmBudget)
		defer cancel()
		if err := fetch(bg); err != nil {
			p.log.Printf("%s: warm %s: %v", p.Kind.Name, s.Username(), err)
		}
	}()
}

// Close waits for the mirror's syncs and closes its file.
func (p *Provider) Close() error { return p.mirror.Close() }

// domainURL resolves the domain's endpoint from DNS and config only; nil without error means none.
func domainURL(srv *alborz.Server, kind Kind, domain string) (*url.URL, string, error) {
	secure, plain := kind.Schemes[0], kind.Schemes[1]
	record := ""
	u, err := srv.Upstream(domain, kind.Name)
	if _, ok := err.(*alborz.NoUpstreamError); ok {
		return nil, "", nil
	} else if err != nil {
		return nil, "", fmt.Errorf("%s: domain %q: failed to parse upstream %s server: %v", kind.Name, domain, kind.Label, err)
	}
	v := *u // don't mutate the server's upstream config
	u = &v
	switch u.Scheme {
	case secure:
		u.Scheme = "https"
	case plain, "http+insecure":
		u.Scheme = "http"
	}
	if u.Scheme == "" {
		// The timeout bounds a resolver that would otherwise hang startup.
		ctx, cancel := context.WithTimeout(context.Background(), alborz.RoundTripTimeout)
		defer cancel()
		s, err := kind.Discover(ctx, u.Host)
		if err != nil {
			if !unpublished(ctx, kind.Name+"s", u.Host) {
				srv.Logger().Printf("%s: domain %q: failed to discover %s server: %v", kind.Name, domain, kind.Label, err)
			} else if srv.Options.Debug {
				srv.Logger().Printf("%s: domain %q: publishes no %s server", kind.Name, domain, kind.Label)
			}
			return nil, "", nil
		}
		u, err = url.Parse(s)
		if err != nil {
			return nil, "", fmt.Errorf("%s: Discover returned an invalid URL: %v", kind.Name, err)
		}
		service := kind.Name
		if u.Scheme == "https" {
			service += "s"
		}
		record = "_" + service + "._tcp." + domain
	}

	if srv.Options.Debug {
		srv.Logger().Printf("Domain %q: configured upstream %s server: %v", domain, kind.Label, u)
	}
	return u, record, nil
}

// unpublished tells a domain that offers no such service, by an absent SRV record or the
// target "." (RFC 2782), from a lookup that failed: the discovery's error does not say which.
func unpublished(ctx context.Context, service, domain string) bool {
	_, addrs, err := net.DefaultResolver.LookupSRV(ctx, service, "tcp", domain)
	var dnsErr *net.DNSError
	notFound := errors.As(err, &dnsErr) && dnsErr.IsNotFound
	if err != nil && !notFound {
		return false
	}
	return len(addrs) == 0 || len(addrs) == 1 && addrs[0].Target == "."
}
