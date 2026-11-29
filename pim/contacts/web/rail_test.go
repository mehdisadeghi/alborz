package web_test

import (
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// The address book's own pages keep the rail, as the calendar's do: the create form, the book's
// page and its import all sit under /address-books, whose root is not the list's.
func TestAddressBookPagesKeepTheRail(t *testing.T) {
	_, c := SignedIn(t, User)
	friends := Here + c.CreateBook(t, "Friends")
	if page := c.Page(t, "contacts.books.create"); !strings.Contains(page, `<aside id="page-rail">`) {
		t.Error("the create form has no rail: the sidebar disappeared")
	}
	if page := c.Page(t, "contacts.book", friends); !strings.Contains(page, `<aside id="page-rail">`) {
		t.Error("the book's page has no rail: the sidebar disappeared")
	}
}
