package mail

import (
	"bufio"
	"strings"
	"testing"

	"github.com/emersion/go-message/textproto"
)

// A real Amazon-SES phishing delivery: the From domain's DMARC policy is
// none, so its pass stands behind nothing. Folded, as it arrived.
const arcOnlyHeader = "ARC-Authentication-Results: i=1;\r\n" +
	"    mail.example.org;\r\n" +
	"    dkim=pass header.d=noticesdesk.com header.b=NA9EQuED;\r\n" +
	"    spf=pass smtp.mailfrom=010001a20de87b03@amazonses.com;\r\n" +
	"    dmarc=pass (policy=none) header.from=noticesdesk.com\r\n"

func TestReadAuthResultsRejectsARC(t *testing.T) {
	h, _ := textproto.ReadHeader(bufio.NewReader(strings.NewReader(arcOnlyHeader + "\r\n")))
	if r := readAuthResults(h, "mail.example.org"); r != nil {
		t.Errorf("an unsealed ARC line was believed: %+v", r)
	}
}

func TestReadAuthResultsReadsPolicy(t *testing.T) {
	h, _ := textproto.ReadHeader(bufio.NewReader(strings.NewReader(
		"Authentication-Results: mail.example.org;\r\n" +
			"    dmarc=pass (policy=none) header.from=noticesdesk.com\r\n\r\n")))
	r := readAuthResults(h, "mail.example.org")
	if r == nil {
		t.Fatal("the server's verdict was not read")
	}
	if r.DMARC != "pass" {
		t.Errorf("DMARC = %q", r.DMARC)
	}
	if r.DMARCPolicy != "none" {
		t.Errorf("DMARCPolicy = %q, want none", r.DMARCPolicy)
	}
}

func TestVouchesPolicyNone(t *testing.T) {
	t.Run("none does not vouch", func(t *testing.T) {
		a := AuthResults{DMARC: "pass", DMARCPolicy: "none"}
		if a.Vouches("noticesdesk.com") {
			t.Error("a policy of none stood behind a domain")
		}
	})
	t.Run("an unstated policy fails open", func(t *testing.T) {
		a := AuthResults{DMARC: "pass"}
		if !a.Vouches("noticesdesk.com") {
			t.Error("a pass with no policy comment lost its vouch")
		}
	})
	t.Run("a stated policy vouches", func(t *testing.T) {
		a := AuthResults{DMARC: "pass", DMARCPolicy: "reject"}
		if !a.Vouches("noticesdesk.com") {
			t.Error("a policy of reject did not vouch for its own domain")
		}
	})
	t.Run("a DKIM pass vouches for the signing domain", func(t *testing.T) {
		a := AuthResults{DKIM: "pass", DKIMDomain: "noticesdesk.com"}
		if !a.Vouches("noticesdesk.com") {
			t.Error("a DKIM pass did not vouch for the signing domain")
		}
	})
}

func TestEnforces(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    AuthResults
		want bool
	}{
		{"policy none", AuthResults{DMARC: "pass", DMARCPolicy: "none"}, false},
		{"policy reject", AuthResults{DMARC: "pass", DMARCPolicy: "reject"}, true},
		{"no policy stated", AuthResults{DMARC: "pass"}, true},
		// A DMARC pass under none is not enforced, but an aligned DKIM
		// still vouches while no DMARC pass is reported (ADR 106).
		{"dmarc fail under none, aligned dkim", AuthResults{DMARC: "fail", DMARCPolicy: "none", DKIM: "pass", DKIMDomain: "noticesdesk.com"}, true},
		{"dmarc pass under none, aligned dkim", AuthResults{DMARC: "pass", DMARCPolicy: "none", DKIM: "pass", DKIMDomain: "noticesdesk.com"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.a.Enforces("noticesdesk.com"); got != tc.want {
				t.Errorf("Enforces = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDMARCPolicySpellings(t *testing.T) {
	for _, tc := range []struct {
		value, want string
	}{
		{"dmarc=pass (policy=none) header.from=x.org", "none"},
		{"dmarc=pass (p=quarantine) header.from=x.org", "quarantine"},
		{"dmarc=pass (p=NONE sp=QUARANTINE dis=NONE) header.from=x.org", "none"},
		{"dmarc=pass (sp=none p=reject) header.from=x.org", "reject"},
		{"dmarc=fail policy=reject header.from=x.org", "reject"},
		{"dmarc=pass header.from=x.org", ""},
		{"dkim=pass (2048-bit key) header.d=x.org", ""},
		{"spf=pass (p=none) smtp.mailfrom=a@x.org; dmarc=pass (p=none) header.from=x.org", "none"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			if got := dmarcPolicy(tc.value); got != tc.want {
				t.Errorf("dmarcPolicy = %q, want %q", got, tc.want)
			}
		})
	}
}
