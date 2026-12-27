package web_test

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// A sign-in goes on to the page that asked for it, and never off the site.
func TestSignInStaysOnTheSite(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	// A desktop acknowledges its first tour separately from the sign-in.
	c := a.SignIn(t, User)
	if resp := c.Post(t, "core.tour.seen", nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("acknowledging the tour answered %s", resp.Status)
	}
	inbox := a.Path("mail.mailbox", "INBOX")
	for next, want := range map[string]string{
		a.Path("settings.profile"): a.Path("settings.profile"),
		"//evil.example/":          inbox,
		"https://evil.example/":    inbox,
		`/\evil`:                   inbox,
		a.Path("auth.login"):       inbox,
	} {
		resp := a.Client().Post(t, "auth.login", url.Values{"username": {User}, "password": {Password}, "next": {next}})
		if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || got != want {
			t.Errorf("next %q answered %s to %q, want %q", next, resp.Status, got, want)
		}
	}
}

func TestAccountsScopeAndSignOut(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	c.SignIn(t, User2)

	merged := c.Page(t, "mail.mailbox", "INBOX")
	for _, account := range []string{User, User2} {
		if !strings.Contains(merged, `href="`+a.Path("mail.mailbox", "INBOX", url.Values{"account": {account}})+`"`) {
			t.Errorf("the merged view's rail does not offer %s", account)
		}
	}
	scoped := c.Page(t, "mail.mailbox", "INBOX", url.Values{"account": {User2}})
	if !strings.Contains(scoped, `aria-label="`+T(t, "nav.accounts")+": "+User2+`"`) {
		t.Errorf("a page scoped to %s does not say so in the nav", User2)
	}

	for _, account := range []string{User, User2} {
		if resp := c.Post(t, "auth.logout", url.Values{"account": {account}}); resp.StatusCode != http.StatusFound {
			t.Fatalf("logout %s: %s", account, resp.Status)
		}
	}
	resp := c.Post(t, "mail.mailbox", nil, "INBOX")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), a.Path("auth.login")) {
		t.Errorf("after signing out of every account a page still answered %s to %s", resp.Status, resp.Header.Get("Location"))
	}
}

func TestSignOutOfAllAccounts(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	c.SignIn(t, User2)
	resp := c.Post(t, "auth.logout", url.Values{"all": {"1"}})
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != a.Path("auth.login") {
		t.Fatalf("signing out of all accounts answered %s to %s", resp.Status, resp.Header.Get("Location"))
	}
	if got := len(a.Server.Logins()); got != 0 {
		t.Errorf("%d logins remain", got)
	}
	resp = c.Get(t, "mail.mailbox", "INBOX")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), a.Path("auth.login")) {
		t.Errorf("after signing out of all accounts a page answered %s to %s", resp.Status, resp.Header.Get("Location"))
	}
}

func TestGetLoginCannotAddAnAccount(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.Client()
	resp := c.Get(t, "auth.login", url.Values{"username": {User}, "password": {Password}, "remember-me": {"on"}})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET login answered %s", resp.Status)
	}
	if got := len(a.Server.Logins()); got != 0 {
		t.Errorf("GET authenticated %d accounts", got)
	}
	c.SignIn(t, User)
	c.Get(t, "auth.login", url.Values{"add": {"1"}, "username": {User2}, "password": {Password}})
	if got := len(a.Server.Logins()); got != 1 {
		t.Errorf("GET added an account: %d logins", got)
	}
}

func TestRememberedLoginSurvivesRestart(t *testing.T) {
	t.Parallel()
	for _, remember := range []bool{true, false} {
		name := "remembered"
		if !remember {
			name = "not remembered"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			a := Alborz(t, DataDir(dir))
			c := a.Client()
			form := url.Values{"username": {User}, "password": {Password}}
			if remember {
				form.Set("remember-me", "on")
			}
			if resp := c.Post(t, "auth.login", form); resp.StatusCode != http.StatusFound {
				t.Fatal(resp.Status)
			}
			if resp := c.Get(t, "settings.profile"); resp.StatusCode != http.StatusOK {
				t.Fatalf("before restart: %s", resp.Status)
			}
			a.Close()

			// The rig keeps its login key; retain the data directory, upstream and browser cookies too.
			restarted := Alborz(t, DataDir(dir), WithIMAP(a.IMAP))
			resumed := restarted.Client()
			resumed.HTTP.Jar = c.HTTP.Jar
			resp := resumed.Get(t, "settings.profile")
			if remember {
				if resp.StatusCode != http.StatusOK || len(restarted.Server.Logins()) != 1 {
					t.Fatalf("remembered login did not resume: %s, %d logins", resp.Status, len(restarted.Server.Logins()))
				}
			} else if resp.StatusCode != http.StatusFound ||
				!strings.HasPrefix(resp.Header.Get("Location"), restarted.Path("auth.login")) ||
				len(restarted.Server.Logins()) != 0 {
				t.Fatalf("nonremembered login resumed: %s to %q, %d logins", resp.Status,
					resp.Header.Get("Location"), len(restarted.Server.Logins()))
			}
		})
	}
}

func TestRemovingLastRememberedAccountDeletesPersistedCredentials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := Alborz(t, DataDir(dir))
	c := a.Client()
	resp := c.Post(t, "auth.login", url.Values{"username": {User}, "password": {Password}, "remember-me": {"on"}})
	if resp.StatusCode != http.StatusFound {
		t.Fatal(resp.Status)
	}
	c.SignIn(t, User2)
	var id string
	signed, err := a.Server.Sessions.SignedIn(User, "")
	if err != nil || len(signed) != 1 {
		t.Fatalf("sessions=%v err=%v", signed, err)
	}
	id = signed[0].ID
	if err := a.Server.Sessions.SignOut(id, User); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Server.SessionRecords.Load(id); ok {
		t.Error("removed credentials remain on disk and can be restored after restart")
	}
	if !a.Server.Sessions.Holds(id, User2) {
		t.Error("unremembered account was signed out")
	}
	a.Close()
	restarted := Alborz(t, DataDir(dir), WithIMAP(a.IMAP))
	resumed := restarted.Client()
	resumed.HTTP.Jar = c.HTTP.Jar
	if resp := resumed.Get(t, "auth.login"); resp.StatusCode != http.StatusOK {
		t.Errorf("restart restored removed account: %s", resp.Status)
	}
	if got := len(restarted.Server.Logins()); got != 0 {
		t.Errorf("restart authenticated %d removed accounts", got)
	}
}

// A mail server that takes no connection is named in the sign-in's alert, with why.
func TestSignInSaysWhichServerDidNotAnswer(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := ln.Addr().String()
	ln.Close()
	a := Alborz(t, Upstream("elsewhere.local", "imap+insecure://"+gone))
	resp := a.Client().Post(t, "auth.login", url.Values{"username": {Elsewhere}, "password": {Password}})
	at := "\u2066" + Elsewhere + "\u2069 (\u2066" + gone + "\u2069: " + T(t, "upstream.refused") + ")"
	if resp.StatusCode != http.StatusServiceUnavailable || !Says(t, NoticeBar(resp.Text), "upstream.noanswer", T(t, "upstream.mail"), at) {
		t.Errorf("%s: %s", resp.Status, NoticeBar(resp.Text))
	}
}
