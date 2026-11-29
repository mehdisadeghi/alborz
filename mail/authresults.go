package mail

import (
	"net/mail"
	"regexp"
	"strings"

	"github.com/emersion/go-message/textproto"
	"github.com/emersion/go-msgauth/authres"
)

// AuthResults is the receiving server's verdict on a sender (RFC 8601).
type AuthResults struct {
	SPF, DKIM, DMARC string
	// MailFrom is the envelope sender the SPF check was made about.
	MailFrom string
	// DKIMDomain is the domain the DKIM verdict is about (header.d).
	DKIMDomain string
	// DMARCPolicy is the policy the From domain publishes (p=), read
	// from the policy comment or parameter. Empty when unstated.
	DMARCPolicy string
}

// Failed reports whether any check failed.
func (a AuthResults) Failed() bool {
	return isFailure(a.SPF) || isFailure(a.DKIM) || isFailure(a.DMARC)
}

// Vouches reports whether domain stood behind this delivery. A pass
// under a policy of none still proves alignment, but RFC 7489 §6.6.1
// says the Domain Owner requests no action from the receiver; the
// stronger promise a rescue needs is read by Enforces.
func (a AuthResults) Vouches(domain string) bool {
	if a.DMARC == "pass" && a.DMARCPolicy != "none" {
		return true
	}
	if a.DKIM != "pass" || domain == "" {
		return false
	}
	d := strings.ToLower(a.DKIMDomain)
	domain = strings.ToLower(domain)
	return d == domain || strings.HasSuffix(domain, "."+d) || strings.HasSuffix(d, "."+domain)
}

func isFailure(verdict string) bool {
	switch verdict {
	case "fail", "softfail", "permerror", "temperror", "policy":
		return true
	}
	return false
}

// Enforces reports whether authentication is strong enough to move mail
// on the From domain's name: a DMARC pass under a policy other than
// none, or, where DMARC did not pass, the aligned DKIM pass Vouches
// already reads. A pass proves alignment either way; only a policy
// promises the Domain Owner wanted it enforced.
func (a AuthResults) Enforces(domain string) bool {
	if a.DMARC == "pass" {
		return a.DMARCPolicy != "none"
	}
	return a.Vouches(domain)
}

// Only the topmost match is believed: anything below it may be the sender's.
// The ARC set is not read: its results line can name any server, and only
// a verified ARC-Seal says who wrote it (TestAuthenticationResultsRequireTheExactLocalServer).
func readAuthResults(h textproto.Header, trusted string) *AuthResults {
	trusted = strings.TrimSpace(strings.ToLower(trusted))
	if trusted == "" {
		return nil
	}
	fields := h.FieldsByKey("Authentication-Results")
	for fields.Next() {
		id, results, ok := parseAuthResults(fields.Value())
		if !ok || id != trusted {
			continue
		}
		results.DMARCPolicy = dmarcPolicy(fields.Value())
		return results
	}
	return nil
}

// The authres parser reads comments away, and servers write the DMARC
// policy in one: `dmarc=pass (p=NONE sp=QUARANTINE dis=NONE)`, Gmail's
// shape. Fixing that in the fork means republishing it, so one regex
// reads the first p= or policy= after the dmarc token, within the
// semicolon-separated result, never mistaking sp= for p=.
var dmarcPolicies = regexp.MustCompile(`dmarc=[a-z]+\b[^;]*?\b(?:p|policy)\s*=\s*([a-z]+)`)

func dmarcPolicy(value string) string {
	m := dmarcPolicies.FindStringSubmatch(strings.ToLower(value))
	if m == nil {
		return ""
	}
	return m[1]
}

func parseAuthResults(value string) (string, *AuthResults, bool) {
	id, results, err := authres.Parse(value)
	if err != nil || id == "" {
		return "", nil, false
	}
	out := &AuthResults{}
	for _, result := range results {
		switch r := result.(type) {
		case *authres.SPFResult:
			out.SPF, out.MailFrom = string(r.Value), r.From
		case *authres.DKIMResult:
			out.DKIM, out.DKIMDomain = string(r.Value), r.Domain
		case *authres.DMARCResult:
			out.DMARC = string(r.Value)
		}
	}
	return strings.ToLower(id), out, true
}

// ForwardedBy names the mailbox that passed a message on, or "" when
// nothing can be said for certain.
func ForwardedBy(h textproto.Header, trusted, listID string) string {
	if listID != "" {
		return ""
	}
	results := readAuthResults(h, trusted)
	if results == nil || results.SPF != "pass" || results.MailFrom == "" {
		return ""
	}

	envelope := normalizeMessageID(results.MailFrom)
	at := strings.LastIndex(envelope, "@")
	if at <= 0 {
		return ""
	}
	domain := envelope[at+1:]

	from := h.Get("From")
	addr, err := mail.ParseAddress(from)
	if err != nil {
		return ""
	}
	fromAt := strings.LastIndex(addr.Address, "@")
	if fromAt < 0 || strings.EqualFold(addr.Address[fromAt+1:], domain) {
		return ""
	}

	// The subaddress is routing detail; the mailbox is what is named.
	local := envelope[:at]
	if plus := strings.IndexByte(local, '+'); plus > 0 {
		local = local[:plus]
	}
	return local + "@" + domain
}
