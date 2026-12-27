package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// A calendar object deleted through DAV is on the trash page, and the page puts it back.
func TestDeletedObjectIsOnTheTrashPageAndComesBack(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	home := CalendarsOf(User) + "work/"
	if resp := a.DAV(t, "MKCALENDAR", home, nil, ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("making the calendar answered %s", resp.Status)
	}
	a.Put(t, home+"e1.ics", "text/calendar", Event("e1", "Lunch"))
	if resp := a.DAV(t, http.MethodDelete, home+"e1.ics", nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the event answered %s", resp.Status)
	}

	page := c.Page(t, "calendar.trash")
	if !Says(t, page, "aside.trash") || !strings.Contains(page, "Lunch") {
		t.Fatalf("the trash page does not name the deleted event by its summary:\n%s", page)
	}
	id := Between(page, `name="id" value="`, `"`)
	if id == "" {
		t.Fatalf("the trash page carries no entry identifier:\n%s", page)
	}
	if resp := c.Post(t, "calendar.trash.restore", url.Values{"id": {id}, "account": {User}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("restoring answered %s", resp.Status)
	}
	if resp := a.DAV(t, http.MethodGet, home+"e1.ics", nil, ""); resp.StatusCode != http.StatusOK {
		t.Errorf("the restored object answers %s", resp.Status)
	}
	if page := c.Page(t, "calendar.trash"); !Says(t, page, "common.empty") {
		t.Errorf("the restored entry is still on the trash page")
	}
}

// Emptying the trash drops every entry, at one press of the button.
func TestEmptyingTheTrashLeavesNothing(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	home := CalendarsOf(User) + "work/"
	if resp := a.DAV(t, "MKCALENDAR", home, nil, ""); resp.StatusCode != http.StatusCreated {
		t.Fatalf("making the calendar answered %s", resp.Status)
	}
	a.Put(t, home+"e1.ics", "text/calendar", Event("e1", "Lunch"))
	a.DAV(t, http.MethodDelete, home+"e1.ics", nil, "")
	page := c.Page(t, "calendar.trash")
	if !strings.Contains(page, "e1.ics") || strings.Contains(page, `name="confirm"`) {
		t.Fatalf("the trash page asks for a confirmation")
	}
	if resp := c.Post(t, "calendar.trash.empty", nil); resp.StatusCode != http.StatusFound {
		t.Fatalf("emptying answered %s", resp.Status)
	}
	if page := c.Page(t, "calendar.trash"); !Says(t, page, "common.empty") {
		t.Errorf("the trash still holds entries after emptying")
	}
}

// A deleted calendar is on the page as a collection, and restoring puts it and its events back.
func TestDeletedCalendarComesBackFromTheTrashPage(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	home := c.CreateCalendar(t, "Plans", "")
	a.Put(t, home+"e1.ics", "text/calendar", Event("e1", "Lunch"))
	if resp := c.Post(t, "calendar.collection.delete", nil, Here+home); resp.StatusCode != http.StatusFound {
		t.Fatalf("deleting the calendar answered %s", resp.Status)
	}
	page := c.Page(t, "calendar.trash")
	if !strings.Contains(page, "Plans") {
		t.Fatalf("the deleted calendar is not on the trash page:\n%s", page)
	}
	id := Between(page, `name="id" value="`, `"`)
	if id == "" {
		t.Fatalf("no entry identifier on the page:\n%s", page)
	}
	if resp := c.Post(t, "calendar.trash.restore", url.Values{"id": {id}, "account": {User}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("restoring answered %s", resp.Status)
	}
	if got := c.Listed(t)[Here+home]; !got {
		t.Errorf("the calendar is not listed again; listed: %v", c.Listed(t))
	}
	if resp := a.DAV(t, http.MethodGet, home+"e1.ics", nil, ""); resp.StatusCode != http.StatusOK {
		t.Errorf("the restored event answers %s", resp.Status)
	}
}

// The trash is per section: a deleted contact is on the contacts' page, not the calendar's.
func TestEachSectionKeepsItsOwnTrash(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	book := c.CreateBook(t, "Friends")
	a.Put(t, book+"ada.vcf", "text/vcard", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:ada\r\nFN:Ada Lovelace\r\nEND:VCARD\r\n")
	if resp := a.DAV(t, http.MethodDelete, book+"ada.vcf", nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the contact answered %s", resp.Status)
	}
	if page := c.Page(t, "contacts.trash"); !strings.Contains(page, "Ada Lovelace") {
		t.Errorf("the contacts' trash page does not name the deleted contact by its name:\n%s", page)
	}
	if page := c.Page(t, "calendar.trash"); strings.Contains(page, "Ada Lovelace") {
		t.Errorf("the deleted contact is on the calendar's trash page")
	}
}

// A deleted object that says nothing is named as untitled, not by the identifier its file carries.
func TestASilentDeletionIsNamedAsUntitled(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	book := c.CreateBook(t, "Friends")
	const file = "78e95b7d-a73c-408a-aa17-e0ac818c695f.vcf"
	a.Put(t, book+file, "text/vcard", "BEGIN:VCARD\r\nVERSION:3.0\r\nEND:VCARD\r\n")
	if resp := a.DAV(t, http.MethodDelete, book+file, nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the contact answered %s", resp.Status)
	}
	page := c.Page(t, "contacts.trash")
	if !Says(t, page, "pim.trash.untitled") {
		t.Errorf("the page names the silent contact by its file:\n%s", page)
	}
	// The file stays on the row to read over, so the row is not left without a name at all.
	if !strings.Contains(page, file) {
		t.Errorf("the row does not carry the file it was saved under:\n%s", page)
	}
}

// With the trash off a delete is final; turned back on, a delete waits in it again.
func TestTheReaderCanTurnTheTrashOff(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	home := c.CreateCalendar(t, "Plans", "")
	a.Put(t, home+"e1.ics", "text/calendar", Event("e1", "Lunch"))
	if page := c.Page(t, "settings.profile"); !Says(t, page, "settings.keeptrash") {
		t.Errorf("the settings page does not offer the choice")
	}
	if resp := c.Post(t, "settings.profile", url.Values{"trash_preferences": {"1"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("turning the trash off answered %s", resp.Status)
	}
	if resp := a.DAV(t, http.MethodDelete, home+"e1.ics", nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the event answered %s", resp.Status)
	}
	if page := c.Page(t, "calendar.trash"); !Says(t, page, "common.empty") {
		t.Errorf("a delete with the trash off left an entry")
	}
	// Back on, a delete is kept again.
	if resp := c.Post(t, "settings.profile", url.Values{"trash_preferences": {"1"}, "keep_deleted": {"1"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("turning the trash on answered %s", resp.Status)
	}
	a.Put(t, home+"e2.ics", "text/calendar", Event("e2", "Dinner"))
	if resp := a.DAV(t, http.MethodDelete, home+"e2.ics", nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the event answered %s", resp.Status)
	}
	if page := c.Page(t, "calendar.trash"); !strings.Contains(page, "e2.ics") {
		t.Errorf("a delete with the trash on was not kept")
	}
}

// A deleted object is on the section's page even when its collection holds other kinds, and the
// trash page keeps the section's starred views beside it.
func TestTrashPageKeepsTheSectionViews(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	home := c.CreateCalendar(t, "Plans", "")
	a.Put(t, home+"e1.ics", "text/calendar", Event("e1", "Lunch"))
	// An event in a calendar that holds every kind, with a timezone as real clients write it.
	zoned := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VTIMEZONE\r\nTZID:Europe/Berlin\r\nEND:VTIMEZONE\r\n" +
		"BEGIN:VEVENT\r\nUID:e2\r\nDTSTAMP:20260901T080000Z\r\nDTSTART;TZID=Europe/Berlin:20260915T100000\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	a.Put(t, home+"e2.ics", "text/calendar", zoned)
	if resp := a.DAV(t, http.MethodDelete, home+"e1.ics", nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the event answered %s", resp.Status)
	}
	page := c.Page(t, "calendar.trash")
	if !strings.Contains(page, "e1.ics") {
		t.Errorf("the deleted event is not on the trash page:\n%s", page)
	}
	if !strings.Contains(page, `view=starred`) {
		t.Errorf("the trash page lost the section's starred view:\n%s", page)
	}
}

// Deleting from the web's own delete button keeps the object when the account keeps deleted items,
// which is the default.
func TestADeleteFromThePageKeepsTheObject(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	home := c.CreateCalendar(t, "Plans", "")
	a.Put(t, home+"e1.ics", "text/calendar", Event("e1", "Lunch"))
	if resp := c.Post(t, "calendar.event.delete", nil, Here+home+"e1.ics"); resp.StatusCode != http.StatusFound {
		t.Fatalf("deleting the event answered %s", resp.Status)
	}
	if page := c.Page(t, "calendar.trash"); !strings.Contains(page, "e1.ics") {
		t.Fatalf("the deleted event is not on the trash page:\n%s", page)
	}
}

// A feed a reader subscribes to is theirs to remove and to bring back, so its delete waits in the trash.
func TestARemovedFeedWaitsInTheTrash(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	home := c.CreateCalendar(t, "Plans", "")
	a.Put(t, home+"e1.ics", "text/calendar", Event("e1", "Lunch"))
	if resp := c.Post(t, "calendar.collection.delete", nil, Here+home); resp.StatusCode != http.StatusFound {
		t.Fatalf("deleting the calendar answered %s", resp.Status)
	}
	page := c.Page(t, "calendar.trash")
	if !strings.Contains(page, "Plans") {
		t.Fatalf("the deleted calendar is not on the trash page:\n%s", page)
	}
}

// The new-object form opens with the list's collection chosen, and the landing keeps to it.
func TestAFormOpensOnTheListCollection(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	ab := c.CreateBook(t, "AB")
	c.CreateBook(t, "Other")
	form := c.Page(t, "contacts.contact.create", url.Values{"book": {Here + ab}})
	if chosen := SelectedValue(form, "addressbook"); chosen != User+"|"+Here+ab {
		t.Fatalf("the form opens on %s, want the list's collection", chosen)
	}
	resp := c.Post(t, "contacts.contact.create", url.Values{"fn": {"Ada"}, "addressbook": {User + "|" + Here + ab}})
	at := resp.Header.Get("Location")
	u, err := url.Parse(at)
	if err != nil || u.Path != a.Path("contacts.list") || u.Query().Get("book") != Here+ab {
		t.Fatalf("creating landed on %s, want the list narrowed to the book", at)
	}
	if v := u.Query()["account"]; len(v) != 1 || v[0] != User {
		t.Fatalf("creating landed on %s, want one account parameter", at)
	}
}

// A deleted object of an account the page is in, which is not the session's first, is written back as
// its owner: the first login cannot write in a collection it does not own.
func TestRestoringInAnotherAccountPutsTheObjectBack(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.Client()
	c.SignIn(t, User)
	c.SignIn(t, User2)
	book := BooksOf(User2) + "friends/"
	if resp := c.Post(t, "contacts.books.create", url.Values{"place": {User2 + "|here"}, "name": {"Friends"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("making the address book answered %s", resp.Status)
	}
	vcard := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:ada\r\nFN:Ada Lovelace\r\nEND:VCARD\r\n"
	if resp := a.DAVAs(t, User2, http.MethodPut, book+"ada.vcf", "text/vcard", vcard); resp.StatusCode != http.StatusCreated {
		t.Fatalf("writing the contact answered %s", resp.Status)
	}
	if resp := a.DAVAs(t, User2, http.MethodDelete, book+"ada.vcf", "", ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the contact answered %s", resp.Status)
	}
	trash := a.Path("contacts.trash", url.Values{"account": {User2}})
	page := c.Follow(t, trash)
	id := Between(page, `name="id" value="`, `"`)
	if id == "" {
		t.Fatalf("the second account's deleted contact is not on its trash page:\n%s", page)
	}
	resp := c.Post(t, "contacts.trash.restore", url.Values{"id": {id}, "account": {User2}, "next": {trash}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("restoring answered %s", resp.Status)
	}
	if at := resp.Header.Get("Location"); at != trash {
		t.Errorf("restoring lands on %s, want the trash page in the account it is in", at)
	}
	if page := c.Follow(t, resp.Header.Get("Location")); !Says(t, page, "common.empty") {
		t.Errorf("the restored contact is still on the trash page: %q", NoticeBar(page))
	}
	if resp := a.DAVAs(t, User2, http.MethodGet, book+"ada.vcf", "", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("the restored contact answers %s", resp.Status)
	}
}

// A deleted collection of an account the page is in comes back with its objects, written as its owner.
func TestRestoringABookInAnotherAccountPutsItsContactsBack(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.Client()
	c.SignIn(t, User)
	c.SignIn(t, User2)
	book := BooksOf(User2) + "friends/"
	if resp := c.Post(t, "contacts.books.create", url.Values{"place": {User2 + "|here"}, "name": {"Friends"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("making the address book answered %s", resp.Status)
	}
	vcard := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:ada\r\nFN:Ada Lovelace\r\nEND:VCARD\r\n"
	if resp := a.DAVAs(t, User2, http.MethodPut, book+"ada.vcf", "text/vcard", vcard); resp.StatusCode != http.StatusCreated {
		t.Fatalf("writing the contact answered %s", resp.Status)
	}
	if resp := a.DAVAs(t, User2, http.MethodDelete, book, "", ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting the address book answered %s", resp.Status)
	}
	trash := a.Path("contacts.trash", url.Values{"account": {User2}})
	page := c.Follow(t, trash)
	id := Between(page, `name="id" value="`, `"`)
	if id == "" {
		t.Fatalf("the second account's deleted address book is not on its trash page:\n%s", page)
	}
	if resp := c.Post(t, "contacts.trash.restore", url.Values{"id": {id}, "account": {User2}, "next": {trash}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("restoring answered %s", resp.Status)
	}
	if resp := a.DAVAs(t, User2, http.MethodGet, book+"ada.vcf", "", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("the restored contact answers %s", resp.Status)
	}
}

// One marked row at a time: an open group leaves the account heading unmarked.
func TestAGroupMarksOnlyItsRow(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	book := c.CreateBook(t, "Friends")
	a.Put(t, book+"group.vcf", "text/vcard", "BEGIN:VCARD\r\nVERSION:4.0\r\nKIND:group\r\nUID:urn:uuid:friends\r\nFN:Friends\r\nEND:VCARD\r\n")
	page := c.Page(t, "contacts.list")
	gi := strings.Index(page, "group=")
	if gi < 0 {
		t.Fatalf("the group is not on the rail:\n%s", page)
	}
	start := strings.LastIndex(page[:gi], `href="`) + len(`href="`)
	end := strings.Index(page[start:], `"`)
	page = c.Follow(t, page[start:start+end])
	i := strings.Index(page, `id="rail-head-`)
	if i < 0 {
		t.Fatalf("the account heading is not on the page:\n%s", page)
	}
	if row := page[i:min(i+300, len(page))]; strings.Contains(row, "active") {
		t.Errorf("the account heading is still marked:\n%s", row)
	}
	if !strings.Contains(page, `<li class="active"><a href="/contacts?group=`) {
		t.Errorf("the group's row is not marked")
	}
}
