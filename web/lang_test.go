package web_test

import (
	"net/http"
	"net/url"
	"regexp"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// The login page's language menu, signed out, is a promise the sign-in keeps: an explicit
// language stays over the account's stored one, and Auto clears it.
func TestLoginLanguageCarries(t *testing.T) {
	a := Alborz(t, WithIMAP(IMAP(t)))
	// A first browser signs in in Persian; the account now holds fa in its stored profile.
	c1 := a.Client()
	c1.Follow(t, a.Path("auth.login")+"?lang=fa")
	c1.Post(t, "auth.login", url.Values{"username": {User}, "password": {Password}})
	if m := regexp.MustCompile(`<html[^>]*lang="([^"]*)"`).FindStringSubmatch(c1.Follow(t, a.Path("mail.mailbox", "INBOX"))); m == nil || m[1] != "fa" {
		t.Fatalf("first browser, chose fa: signed-in lang %v", m)
	}
	// A second browser chooses a language explicitly, then signs in: it stays.
	langs := func() string {
		c := a.Client()
		c.Follow(t, a.Path("auth.login")+"?lang=en")
		c.Post(t, "auth.login", url.Values{"username": {User}, "password": {Password}})
		m := regexp.MustCompile(`<html[^>]*lang="([^"]*)"`).FindStringSubmatch(c.Follow(t, a.Path("mail.mailbox", "INBOX")))
		if m == nil {
			t.Fatal("no page")
		}
		return m[1]
	}
	if got := langs(); got != "en" {
		t.Errorf("chose en, signed-in lang: %s", got)
	}
	// A third chooses Auto: the account's stored language is cleared, not kept.
	c3 := a.Client()
	resp := c3.Do(t, func() *http.Request {
		r, _ := http.NewRequest(http.MethodGet, a.URL+a.Path("auth.login")+"?lang=", nil)
		return r
	}())
	var chose bool
	for _, ck := range resp.Cookies() {
		if ck.Name == "alborz_lang" {
			chose = true
		}
	}
	if !chose {
		t.Fatal("choosing Auto set no language cookie")
	}
	c3.Post(t, "auth.login", url.Values{"username": {User}, "password": {Password}})
	m := regexp.MustCompile(`<html[^>]*lang="([^"]*)"`).FindStringSubmatch(c3.Follow(t, a.Path("mail.mailbox", "INBOX")))
	if m == nil {
		t.Fatal("no page")
	}
	if m[1] != "en" { // The test browser follows no Accept-Language, so Auto reads as English.
		t.Errorf("chose Auto, signed-in lang: %s", m[1])
	}
}
