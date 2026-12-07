package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// A contact kept here is deleted through its page and waits in the trash; the section offers the row.
func TestALocalContactWaitsInTheTrash(t *testing.T) {
	a := Alborz(t)
	c := a.SignIn(t, User)
	c.CreateBook(t, "Friends")
	if list := c.Page(t, "contacts.list"); !strings.Contains(list, `href="/contacts/trash`) {
		t.Fatalf("a section kept here offers no trash row")
	}
	page := c.Page(t, "contacts.contact.create")
	sel := page[strings.Index(page, `name="addressbook"`):]
	sel = sel[:strings.Index(sel, "</select>")]
	vi := strings.Index(sel, `value="`)
	dest := sel[vi+7 : vi+7+strings.Index(sel[vi+7:], `"`)]
	if resp := c.Post(t, "contacts.contact.create", url.Values{"fn": {"Ada"}, "addressbook": {dest}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("creating answered %s", resp.Status)
	}
	list := c.Page(t, "contacts.list")
	ni := strings.Index(list, `class="notice-name" href="`)
	rest := list[ni+len(`class="notice-name" href="`):]
	href := strings.ReplaceAll(rest[:strings.Index(rest, `"`)], "&amp;", "&")
	contact := c.Follow(t, href)
	fi := strings.Index(contact, `action="/contacts/`)
	rest = contact[fi+len(`action="`):]
	action := strings.ReplaceAll(rest[:strings.Index(rest, `"`)], "&amp;", "&")
	if resp := c.PostTo(t, action, url.Values{"next": {"/contacts"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("deleting answered %s", resp.Status)
	}
	trash := c.Page(t, "contacts.trash")
	if Says(t, trash, "pim.trash.none") || !strings.Contains(trash, `action="/contacts/trash/restore"`) {
		t.Fatalf("the deleted contact is not in the trash")
	}
}

// A section kept on another server holds nothing a trash could restore: no row, and the page says so.
func TestASectionOnAnotherServerHasNoTrash(t *testing.T) {
	d := DAV(t, Book(DAVBooks+"team/", "Team"))
	_, c := SignedIn(t, User, WithDAV(d))
	list := c.Page(t, "contacts.list")
	if !strings.Contains(list, "Team") {
		t.Fatalf("the remote book is not listed")
	}
	if strings.Contains(list, `href="/contacts/trash`) {
		t.Errorf("a section kept elsewhere offers a trash")
	}
	if page := c.Page(t, "contacts.trash"); !Says(t, page, "pim.trash.elsewhere") {
		t.Errorf("the trash page does not say the section is kept elsewhere")
	}
}
