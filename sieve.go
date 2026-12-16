package alborz

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"go.guido-berhoerster.org/managesieve"
)

// SieveScript is a script stored on the ManageSieve server.
type SieveScript struct {
	Name   string
	Active bool
}

// SieveClient is the subset of the ManageSieve protocol used by alborz.
type SieveClient interface {
	ListScripts() ([]SieveScript, error)
	GetScript(name string) (string, error)
	// PutScript stores or replaces a script and returns server warnings.
	PutScript(name, content string) (warnings string, err error)
	// ActivateScript makes the named script the only active one; "" deactivates all.
	ActivateScript(name string) error
	DeleteScript(name string) error
	// Implementation and Extensions are what the server announces about itself.
	Implementation() string
	Extensions() []string
	Close() error
}

// dialSieveFunc connects and authenticates to the domain's ManageSieve server.
type dialSieveFunc func(domain, username, password string) (SieveClient, error)

func (s *Server) parseSieveUpstream(domain string) error {
	d := s.domains[domain]

	u, err := s.Upstream(domain, "sieve")
	if _, ok := err.(*NoUpstreamError); ok {
		return nil
	} else if err != nil {
		return fmt.Errorf("domain %q: %v", domain, err)
	}
	if u.Scheme == "" {
		u, d.sieve.found, err = discoverSieve(u.Host)
		if err != nil {
			s.log.Printf("Domain %q: failed to discover ManageSieve server: %v", domain, err)
			return nil
		}
		if u == nil {
			return nil
		}
	}

	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(host, "4190")
	}

	d.sieve.host = host
	d.sieve.insecure = u.Scheme == "sieve+insecure"

	if s.Options.Debug {
		s.log.Printf("Domain %q: configured upstream ManageSieve server: %v", domain, host)
	}
	return nil
}

// Upstreams names the servers an account is talking to.
type Upstreams struct {
	IMAP  string
	SMTP  string
	Sieve string
	// Found is the SRV record each was found at, "" where configured; Security
	// is tls, starttls or none.
	IMAPFound, SMTPFound, SieveFound          string
	IMAPSecurity, smtpSecurity, sieveSecurity string
}

func security(tls, insecure bool) string {
	switch {
	case tls:
		return "tls"
	case insecure:
		return "none"
	}
	return "starttls"
}

// UpstreamsFor names the servers configured for a domain; any may be empty.
func (s *Server) UpstreamsFor(domain string) Upstreams {
	d, ok := s.upstreamsFor(domain)
	if !ok {
		return Upstreams{}
	}
	return Upstreams{
		IMAP: d.imap.host, SMTP: d.smtp.host, Sieve: d.sieve.host,
		IMAPFound: d.imap.found, SMTPFound: d.smtp.found, SieveFound: d.sieve.found,
		IMAPSecurity: security(d.imap.tls, d.imap.insecure), smtpSecurity: security(d.smtp.tls, d.smtp.insecure),
		sieveSecurity: security(false, d.sieve.insecure),
	}
}

// SieveHost names the domain's ManageSieve server, "" when none.
func (s *Server) SieveHost(domain string) string {
	d, ok := s.upstreamsFor(domain)
	if !ok {
		return ""
	}
	return d.sieve.host
}

// SieveEnabled reports whether the domain has a ManageSieve server.
func (s *Server) SieveEnabled(domain string) bool {
	d, ok := s.upstreamsFor(domain)
	return ok && d.sieve.host != ""
}

func (s *Server) dialSieve(domain, username, password string) (SieveClient, error) {
	d, ok := s.upstreamsFor(domain)
	if !ok {
		return nil, fmt.Errorf("no ManageSieve upstream for domain %q", domain)
	}
	if d.sieve.host == "" {
		return nil, fmt.Errorf("ManageSieve is disabled for domain %q", domain)
	}

	host, _, _ := net.SplitHostPort(d.sieve.host)
	// Each handshake step gets its own budget, since greeting, TLS and auth
	// cost very different amounts against a remote proxy.
	conn, err := net.DialTimeout("tcp", d.sieve.host, dialTimeout)
	if err != nil {
		return nil, sieveDown(err, dialTimeout, d.sieve.host, username)
	}
	step := func() { conn.SetDeadline(time.Now().Add(RoundTripTimeout)) }

	step()
	c, err := managesieve.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return nil, sieveDown(err, RoundTripTimeout, d.sieve.host, username)
	}

	if !d.sieve.insecure {
		step()
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			c.Close()
			return nil, sieveDown(fmt.Errorf("STARTTLS failed: %w", err), RoundTripTimeout, d.sieve.host, username)
		}
	}

	step()
	if err := c.Authenticate(managesieve.PlainAuth("", username, password, host)); err != nil {
		c.Close()
		return nil, AuthError{err}
	}
	conn.SetDeadline(time.Time{})

	return &sieveClient{c}, nil
}

// sieveDown is account's server at host that took no connection, or gave no answer within budget.
func sieveDown(err error, budget time.Duration, host, account string) error {
	var slow net.Error
	if errors.As(err, &slow) && slow.Timeout() {
		return Unanswered("sieve", host, account, budget, err)
	}
	return Unanswered("sieve", host, account, 0, err)
}

// sieveClient adapts go.guido-berhoerster.org/managesieve to SieveClient.
type sieveClient struct {
	c *managesieve.Client
}

func (sc *sieveClient) ListScripts() ([]SieveScript, error) {
	names, active, err := sc.c.ListScripts()
	if err != nil {
		return nil, err
	}
	scripts := make([]SieveScript, len(names))
	for i, name := range names {
		scripts[i] = SieveScript{Name: name, Active: name == active}
	}
	return scripts, nil
}

func (sc *sieveClient) Implementation() string { return sc.c.Implementation() }

func (sc *sieveClient) Extensions() []string { return sc.c.Extensions() }

func (sc *sieveClient) GetScript(name string) (string, error) {
	content, err := sc.c.GetScript(name)
	var refused *managesieve.ServerError
	if errors.As(err, &refused) && strings.EqualFold(refused.Code, "NONEXISTENT") {
		return "", NotFound("notfound.script", name)
	}
	return content, err
}

func (sc *sieveClient) PutScript(name, content string) (string, error) {
	return sc.c.PutScript(name, content)
}

func (sc *sieveClient) ActivateScript(name string) error {
	return sc.c.ActivateScript(name)
}

func (sc *sieveClient) DeleteScript(name string) error {
	return sc.c.DeleteScript(name)
}

func (sc *sieveClient) Close() error {
	return sc.c.Close()
}
