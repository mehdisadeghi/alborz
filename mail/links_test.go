package mail

import (
	"bufio"
	"strings"
	"testing"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/textproto"
)

func TestLyingLinks(t *testing.T) {
	for _, tc := range []struct {
		name        string
		text, href  string
		money       bool
		wantWarning bool
	}{
		{"a link that lies", "https://console.aws.amazon.com/billing/payment", "https://us-east-1-7adb01a9680d025b.s3.us-east-1.amazonaws.com/fb5c4ef2", true, true},
		{"a bare host that lies", "console.aws.amazon.com/billing", "https://noticesdesk.com/payment", false, true},
		{"a lie beside an address", "https://paypal.com/login", "http://203.0.113.5/login", false, true},
		{"a click through a sender's tracker", "example.com newsletter", "https://u1234.ct.sendgrid.net/ls/click", false, false},
		{"a shortener may not hide a lie", "https://paypal.com/login", "https://bit.ly/3xYz", false, true},
		{"a regional site of the same name", "amazon.com", "https://www.amazon.de/gp", false, false},
		{"a bucket host is a host", "https://console.aws.amazon.com/billing", "https://s3.amazonaws.com/bucket/key", false, true},
		{"a file name is no host", "report.zip", "https://example.net/get", false, false},
		{"a link to itself", "https://console.aws.amazon.com/billing", "https://console.aws.amazon.com/billing/home", false, false},
		{"the site's own subdomain", "aws.amazon.com", "https://www.amazon.com/gp", false, false},
		{"words, not an address", "Review your payment details", "https://noticesdesk.com/payment", false, false},
		{"an address is no host", "support@example.com", "https://example.net/x", false, false},
		{"a bare name is no address", "Newsletter", "https://example.net/x", false, false},
		{"no link at all", "plain words", "mailto:news@example.net", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Evidence{Anchors: []AnchorClaim{{Text: tc.text, Href: tc.href}}}
			if tc.money {
				e.MoneyWords = []string{"payment"}
				e.Subject = "Payment issue on your account"
			}
			got := lyingLinks(e)
			if (len(got) > 0) != tc.wantWarning {
				t.Fatalf("lyingLinks = %v", got)
			}
			if !tc.wantWarning {
				return
			}
			want := Caution
			if tc.money {
				want = Alarm
			}
			if got[0].Grade != want {
				t.Errorf("grade = %d, want %d", got[0].Grade, want)
			}
		})
	}
}

func TestAnchorsOfTheAWSFraud(t *testing.T) {
	// The HTML part of the message this check is for, its href an S3 bucket.
	raw := "Content-Type: text/html; charset=utf-8\r\n\r\n" +
		"<p>Review your payment details at " +
		"<a href=\"https://us-east-1-7adb01a9680d025b.s3.us-east-1.amazonaws.com/fb5c4ef2a5bb5149228d912d7b525c60\">https://console.aws.amazon.com/billing/payment</a></p>"
	h, _ := textproto.ReadHeader(bufio.NewReader(strings.NewReader(raw)))
	ent, err := message.New(message.Header{Header: h}, strings.NewReader(raw[strings.Index(raw, "\r\n\r\n")+4:]))
	if err != nil {
		t.Fatal(err)
	}
	anchors := anchorClaims(ent.Body)
	if len(anchors) != 1 {
		t.Fatalf("anchors = %v", anchors)
	}
	if anchors[0].Text != "https://console.aws.amazon.com/billing/payment" {
		t.Errorf("text = %q", anchors[0].Text)
	}
	e := &Evidence{Anchors: anchors}
	got := Indicators(e)
	if len(got) == 0 || got[0].Key != "indicator.lyinglink" || got[0].Grade != Caution {
		t.Errorf("Indicators = %v", got)
	}
	// The subject speaks of payment: the caution earns its alarm.
	e.Subject = "Payment issue on your AWS account"
	e.MoneyWords = []string{"payment", "account"}
	if got := Indicators(e); len(got) == 0 || got[0].Grade != Alarm {
		t.Errorf("Indicators = %v", got)
	}
}

func TestBucketLinks(t *testing.T) {
	for _, tc := range []struct {
		name, href string
		money      bool
		want       bool
	}{
		{"a wallet's bucket", "https://us-east-1-5e2de81681c0405f.s3.us-east-1.amazonaws.com/7655a8cd7f6fb45d6b87d832395cb6af", true, true},
		{"a plain bucket", "https://storage.googleapis.com/bucket/report.pdf", false, true},
		{"a bucket by its path", "https://s3.amazonaws.com/bucket/report.pdf", false, true},
		{"a legacy regional bucket", "https://s3-us-west-2.amazonaws.com/bucket/report.pdf", false, true},
		{"the sender's site", "https://wallet.example.com/approve", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Evidence{Anchors: []AnchorClaim{{Text: tc.href, Href: tc.href}}}
			if tc.money {
				e.Subject = "Pending transaction on your wallet"
				e.MoneyWords = []string{"transaction", "wallet"}
			}
			got := bucketLinks(e)
			if (len(got) > 0) != tc.want {
				t.Fatalf("bucketLinks = %v", got)
			}
			if tc.want {
				want := Caution
				if tc.money {
					want = Alarm
				}
				if got[0].Grade != want {
					t.Errorf("grade = %d, want %d", got[0].Grade, want)
				}
			}
		})
	}
}
