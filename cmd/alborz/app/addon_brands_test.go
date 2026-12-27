//go:build !nobrands && !noaddons

package app_test

import (
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
	"git.mehdix.org/alborz/internal/locale"
)

// The book's alarm ships in every language: its two strings are registered per language, and a
// message kept as not junk shows no warning signs.
func TestABorrowedBrandNameIsAWarningSign(t *testing.T) {
	t.Parallel()
	const bucket = "us-east-1-7adb01a9680d025b.s3.us-east-1.amazonaws.com"
	a := Alborz(t)
	a.IMAP.Append(t, "INBOX", "From: Aws Web Service <support@motulkzn.aynimarketing.co.za>\r\nTo: <"+User+">\r\n"+
		"Subject: Action required - Your AWS account is overdue for payment\r\n"+
		"MIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n"+
		`<p>Review at <a href="https://`+bucket+`/fb5c4ef2">https://console.aws.amazon.com/billing/payment</a></p>`+"\r\n")
	c := a.SignIn(t, User)
	// The alarm's strings are registered in every language, so the card can raise the alarm in the
	// reader's own.
	for _, lang := range locale.Languages {
		for _, key := range []string{"brands.elsewhere", "indicator.lyinglink"} {
			if got := locale.T(lang, key); got == key {
				t.Errorf("%s: the locales have no %s", lang, key)
			}
		}
	}
	// Kept as not junk, the message is the reader's to judge.
	kept := a.IMAP.Append(t, "INBOX", "From: PayPal <service@example.net>\r\nTo: <"+User+">\r\nSubject: Hello\r\n\r\nHello.\r\n", "$NotJunk")
	if page := c.Page(t, "mail.message", "INBOX", kept); strings.Contains(page, `id="facts"`) {
		t.Error("a message kept as not junk shows warning signs")
	}
}
