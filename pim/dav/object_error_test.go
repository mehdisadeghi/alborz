package dav

import (
	"errors"
	"strings"
	"testing"
)

// A server's refusal is read as its own words, not as the XML around them.
func TestAServerRefusalIsReadAsItsOwnWords(t *testing.T) {
	const refused = `400 Bad Request: <error xmlns="DAV:"><exception xmlns="http://sabredav.org/ns">Sabre\DAV\Exception\BadRequest</exception><message xmlns="http://sabredav.org/ns">Unknown property: {http://inf-it.com/ns/ab/}addressbook-color</message></error>`
	want := "Unknown property: {http://inf-it.com/ns/ab/}addressbook-color"
	if got := ServerMessage(errors.New(refused)); got.Error() != want {
		t.Errorf("the refusal reads %q, want %q", got.Error(), want)
	}

	// A body with no message, and an error that is no body, are kept as they are.
	const bare = `400 Bad Request: <error xmlns="DAV:"><exception>BadRequest</exception></error>`
	if got := ServerMessage(errors.New(bare)); !strings.Contains(got.Error(), "400 Bad Request") {
		t.Errorf("a body with no message was changed: %q", got.Error())
	}
	plain := errors.New("connection refused")
	if ServerMessage(plain) != plain {
		t.Errorf("an error with no server body was changed: %v", ServerMessage(plain))
	}
}
