package web_test

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// A mail list keeps the wire's own name but links a known sender to their card; a wire that
// names nobody shows the card's name instead.
func TestAKnownSenderLinksToTheCard(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithIMAP(IMAP(t)), WithDAV(DAV(t)))
	c := a.SignIn(t, User)
	book := c.CreateBook(t, "People")
	if resp := c.Post(t, "contacts.contact.create", url.Values{
		"fn": {"Pollito"}, "emails": {"luzma@gmx.de"}, "addressbook": {User + "|" + Here + book},
	}); resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusFound {
		t.Fatalf("creating the contact answered %s", resp.Status)
	}
	a.IMAP.Append(t, "INBOX", "From: \"Luz Zunhiga\" <luzma@gmx.de>\r\nTo: "+User+"\r\nSubject: wire name\r\nDate: Mon, 02 Nov 2026 09:00:00 +0000\r\n\r\nBody.\r\n")
	a.IMAP.Append(t, "INBOX", "From: <luzma@gmx.de>\r\nTo: "+User+"\r\nSubject: bare wire\r\nDate: Mon, 02 Nov 2026 10:00:00 +0000\r\n\r\nBody.\r\n")
	c.Post(t, "mail.mailbox.refresh", nil, "INBOX")
	body := c.Page(t, "mail.mailbox", "INBOX")

	cell := senderCell(t, body, "wire name")
	if got := anchorText(cell); got != "Luz Zunhiga" {
		t.Errorf("the named row shows sender %q, want the wire's name", got)
	}
	if href := anchorHref(cell); !strings.HasPrefix(href, "/contacts/") {
		t.Errorf("the named row links %q, want the contact page", href)
	}

	cell = senderCell(t, body, "bare wire")
	if got := anchorText(cell); got != "Pollito" {
		t.Errorf("the bare row shows sender %q, want the contact name", got)
	}
	if href := anchorHref(cell); !strings.HasPrefix(href, "/contacts/") {
		t.Errorf("the bare row links %q, want the contact page", href)
	}
}

// senderCell is the sender cell of the row whose subject names the mail.
func senderCell(t *testing.T, page, subject string) string {
	t.Helper()
	at := strings.LastIndex(page, subject)
	if at < 0 {
		t.Fatalf("the list does not show %q", subject)
	}
	start := strings.LastIndex(page[:at], `<span class="sender-names"`)
	if start < 0 {
		t.Fatal("the row shows no sender cell")
	}
	m := regexp.MustCompile(`(?s)<span class="sender-names"[\s\S]*?</span>`).FindString(page[start:])
	if m == "" {
		t.Fatal("the row shows no sender cell")
	}
	return m
}

func anchorText(cell string) string {
	m := regexp.MustCompile(`(?s)<a [^>]*>(.*?)</a>`).FindStringSubmatch(cell)
	if m == nil {
		return ""
	}
	return html.UnescapeString(regexp.MustCompile(`(?s)<[^>]*>`).ReplaceAllString(m[1], ""))
}

func anchorHref(cell string) string {
	m := regexp.MustCompile(`<a [^>]*href="([^"]+)"`).FindStringSubmatch(cell)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// A message whose people are all in the books offers no add-to-contacts; one whose recipient is
// not there yet still does.
func TestAAllKnownPageIsNotOfferedToAddToContacts(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	book := c.CreateBook(t, "People")
	for _, fn := range []struct{ name, email string }{{"Pollito", "luzma@gmx.de"}, {"Peer", "peer@example.org"}} {
		if resp := c.Post(t, "contacts.contact.create", url.Values{
			"fn": {fn.name}, "emails": {fn.email}, "addressbook": {User + "|" + Here + book},
		}); resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusFound {
			t.Fatalf("creating %s answered %s", fn.name, resp.Status)
		}
	}
	c.Post(t, "mail.mailbox.refresh", nil, "INBOX")
	known := a.IMAP.Append(t, "INBOX", "From: Luz <luzma@gmx.de>\r\nTo: "+User+"\r\nSubject: all known\r\n\r\nHi.\r\n")
	one := a.IMAP.Append(t, "INBOX", "From: Luz <luzma@gmx.de>\r\nTo: stranger@example.net\r\nSubject: one unknown\r\n\r\nHi.\r\n")

	if page := c.Page(t, "mail.message", "INBOX", strconv.FormatUint(uint64(known), 10)); strings.Contains(page, `<dialog id="add-contact"`) {
		t.Error("a page of only known people offers add to contacts")
	}
	page := c.Page(t, "mail.message", "INBOX", strconv.FormatUint(uint64(one), 10))
	dialog := Between(page, `<dialog id="add-contact"`, "</dialog>")
	if dialog == "" {
		t.Fatal("a page with an unknown recipient offers no add to contacts")
	}
	if !strings.Contains(dialog, "stranger@example.net") {
		t.Error("the dialog does not offer the unknown address")
	}
	if strings.Contains(dialog, "luzma@gmx.de") {
		t.Error("the dialog offers an address a card already holds")
	}
}
