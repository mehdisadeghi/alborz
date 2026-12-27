package alborz

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// maxRemoteRedirects allows a CDN's hop or two, too few to be worth abusing.
const maxRemoteRedirects = 3

// Half the per-host capacity is kept for requests someone waits on.
const (
	connectionsPerHost = 4
	backgroundPerHost  = 2
)

// Outgoing is every request alborz sends over HTTP. Trusted dials servers the
// deployment names or finds; Guarded dials outsider-named servers, public
// addresses only, checked at the socket so redirects and re-resolution cannot escape.
type Outgoing struct {
	Trusted, Guarded http.RoundTripper
}

func NewOutgoing() Outgoing {
	limits := &hostLimits{hosts: make(map[string]*hostLimit)}
	dialer := &net.Dialer{Timeout: dialTimeout, Control: refuseLocal}
	guarded := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: dialTimeout,
	}
	return Outgoing{
		Trusted: limitedTransport{next: http.DefaultTransport, limits: limits},
		Guarded: limitedTransport{next: guarded, limits: limits},
	}
}

// Remote makes a client for a request to a sender-chosen server, which must
// not reach our own network nor use plain http at any hop.
func (o Outgoing) Remote(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: httpsOnly{o.Guarded},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= maxRemoteRedirects {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

type backgroundKey struct{}

// Background marks work nobody waits on, limited to the background share.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

type hostLimit struct{ all, background chan struct{} }

type hostLimits struct {
	mu    sync.Mutex
	hosts map[string]*hostLimit
}

func (p *hostLimits) host(name string) *hostLimit {
	p.mu.Lock()
	defer p.mu.Unlock()
	h := p.hosts[name]
	if h == nil {
		h = &hostLimit{make(chan struct{}, connectionsPerHost), make(chan struct{}, backgroundPerHost)}
		p.hosts[name] = h
	}
	return h
}

// limitedTransport sits below host routing, or every server behind one routed
// address would share its limit.
type limitedTransport struct {
	next   http.RoundTripper
	limits *hostLimits
}

func (t limitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h := t.limits.host(req.URL.Scheme + "://" + req.URL.Host)
	slots := []chan struct{}{h.all}
	if background, _ := req.Context().Value(backgroundKey{}).(bool); background {
		slots = []chan struct{}{h.background, h.all}
	}
	var held []chan struct{}
	release := func() {
		for _, slot := range held {
			<-slot
		}
	}
	for _, slot := range slots {
		select {
		case slot <- struct{}{}:
			held = append(held, slot)
		case <-req.Context().Done():
			release()
			return nil, req.Context().Err()
		}
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		release()
		return nil, err
	}
	resp.Body = limitedBody{resp.Body, sync.OnceFunc(release)}
	return resp, nil
}

type limitedBody struct {
	io.ReadCloser
	release func()
}

func (b limitedBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

type httpsOnly struct{ rt http.RoundTripper }

func (t httpsOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("refusing to fetch %s: not https", req.URL)
	}
	return t.rt.RoundTrip(req)
}

// refuseLocal refuses loopback, link-local and private addresses at dial time.
func refuseLocal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	if !publicAddr(ip) {
		return fmt.Errorf("refusing to connect to %s: not a public address", host)
	}
	return nil
}

// sharedAddressSpace is carrier-grade NAT (RFC 6598), which netip's IsPrivate omits.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// specialUse holds RFC 6890 ranges netip calls global unicast although they are
// not public destinations: this network, IETF assignments, documentation,
// benchmarking, 6to4 relay anycast, reserved, and IPv6 discard/documentation.
var specialUse = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

// Transition prefixes carry an IPv4 address that decides whether they reach the
// public internet or an internal one.
var (
	nat64WellKnown = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour      = netip.MustParsePrefix("2002::/16")
	teredo         = netip.MustParsePrefix("2001::/32")
)

func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedAddressSpace.Contains(ip) {
		return false
	}
	for _, p := range specialUse {
		if p.Contains(ip) {
			return false
		}
	}
	if ip.Is6() {
		b := ip.As16()
		switch {
		case nat64WellKnown.Contains(ip):
			return publicAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		case sixToFour.Contains(ip):
			return publicAddr(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
		case teredo.Contains(ip):
			// Server IPv4 in b[4:8]; client IPv4 in b[12:16] XORed with 0xffff.
			// Either half reaching an internal address makes the relay internal.
			server := netip.AddrFrom4([4]byte{b[4], b[5], b[6], b[7]})
			client := netip.AddrFrom4([4]byte{b[12] ^ 0xff, b[13] ^ 0xff, b[14] ^ 0xff, b[15] ^ 0xff})
			return publicAddr(server) && publicAddr(client)
		}
	}
	return true
}
