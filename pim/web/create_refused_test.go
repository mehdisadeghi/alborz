package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

const colorRefused = `<?xml version="1.0"?><error xmlns="DAV:"><exception xmlns="http://sabredav.org/ns">Sabre\DAV\Exception\BadRequest</exception><message xmlns="http://sabredav.org/ns">Unknown property: {http://inf-it.com/ns/ab/}addressbook-color</message></error>`

// A server that keeps names but not InfCloud's colour is given the book without the colour.
func TestABookIsMadeOnAColorlessServer(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithDAV(DAV(t, RefusingColor(colorRefused))))
	c := a.SignIn(t, User)
	form := url.Values{"place": {User + "|domain"}, "name": {"Friends"}, "color": {"#3366cc"}}
	if resp := c.Post(t, "contacts.books.create", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("creating the book answered %s", resp.Status)
	}
	if page := c.Page(t, "contacts.list"); !strings.Contains(page, "Friends") {
		t.Errorf("the book is not on the list:\n%s", page)
	}
}

// A server that refuses the create as a whole is read as its own words, not as the XML it answers with.
func TestACreateRefusedByTheServerIsReadAsItsOwnWords(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithDAV(DAV(t, RefusingCreate(colorRefused))))
	c := a.SignIn(t, User)
	form := url.Values{"place": {User + "|domain"}, "name": {"Friends"}, "color": {"#3366cc"}}
	page := c.Post(t, "contacts.books.create", form).Text
	if !Says(t, page, "form.saverefused", "Unknown property: {http://inf-it.com/ns/ab/}addressbook-color") {
		t.Errorf("the refusal did not reach the page as the server's words:\n%s", page)
	}
	if strings.Contains(page, "<error") {
		t.Errorf("the XML reached the page:\n%s", page)
	}
}
