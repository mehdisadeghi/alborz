package web_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// A calendar is copied to a new collection: the copy holds the source's objects, the source
// stays as it was, and the notice after a whole copy offers the source's page.
func TestACalendarIsCopiedToANewCollection(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	personal := c.CreateCalendar(t, "Personal", "both")
	chores := c.CreateCalendar(t, "Chores", "tasks")
	a.Put(t, personal+"one.ics", "text/calendar", Event("one", "One"))
	a.Put(t, personal+"two.ics", "text/calendar", Event("two", "Two"))

	form := url.Values{"to": {"new:" + User + "|here"}, "name": {"Backup"}, "color": {"#2255aa"}}
	resp := c.Post(t, "calendar.collection.copy", form, Here+personal)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the copy answered %s, want a redirect: %s", resp.Status, firstNotice(resp.Text))
	}
	backup := Here + CalendarsOf(User) + "backup/"
	page := c.Follow(t, resp.Header.Get("Location"))
	if !strings.Contains(page, "Backup") {
		t.Errorf("the copy did not land on its own page")
	}
	if notice := NoticeBar(page); !strings.Contains(notice, "Copied") || !strings.Contains(notice, "Delete the source") {
		t.Errorf("the notice after the copy is %q", notice)
	}
	// The copy holds what the source holds, and the source is untouched.
	for _, path := range []string{backup, Here + personal} {
		if own := c.Page(t, "calendar.collection", path); !strings.Contains(own, "2 events") {
			t.Errorf("the collection at %s does not hold its 2 events: %q", path, Between(own, "Holds", "<"))
		}
	}
	// The copy wears the colour the form chose.
	if own := c.Page(t, "calendar.collection", backup); !strings.Contains(own, "#2255aa") {
		t.Errorf("the copy does not wear the form's colour")
	}
	// The destination list offers a copy into an existing collection too, never the source itself.
	formPage := c.Page(t, "calendar.collection.copy", Here+chores)
	opts := strings.Join(extractOptions(formPage), "|")
	if !strings.Contains(opts, personal) || strings.Contains(opts, "|"+chores) {
		t.Errorf("the copy form's choices do not hold the other calendars and not the source: %s", opts)
	}
}

// A copy into an existing collection writes the source's objects there; a name the destination
// already holds is refused on the form.
func TestACopyIntoAnExistingCollectionAndATakenName(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	personal := c.CreateCalendar(t, "Personal", "events")
	work := c.CreateCalendar(t, "Work", "events")
	a.Put(t, personal+"one.ics", "text/calendar", Event("one", "One"))

	into := url.Values{"to": {User + "|" + Here + work}}
	resp := c.Post(t, "calendar.collection.copy", into, Here+personal)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("copying into an existing collection answered %s: %s", resp.Status, firstNotice(resp.Text))
	}
	page := c.Follow(t, resp.Header.Get("Location"))
	if !strings.Contains(page, "Work") {
		t.Errorf("the copy into an existing collection did not land on it")
	}
	if own := c.Page(t, "calendar.collection", Here+work); !strings.Contains(own, "1 event") {
		t.Errorf("the copy's objects did not arrive")
	}

	taken := url.Values{"to": {"new:" + User + "|here"}, "name": {"Work"}}
	resp = c.Post(t, "calendar.collection.copy", taken, Here+personal)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(resp.Text, "already exists") {
		t.Fatalf("a taken name answered %s: %s", resp.Status, firstNotice(resp.Text))
	}
}

// An address book is copied as a calendar is.
func TestABookIsCopiedToANewCollection(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	friends := c.CreateBook(t, "Friends")
	a.Put(t, friends+"ada.vcf", "text/vcard", "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:ada\r\nFN:Ada\r\nEND:VCARD\r\n")

	form := url.Values{"to": {"new:" + User + "|here"}, "name": {"People"}}
	resp := c.Post(t, "contacts.book.copy", form, Here+friends)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the copy answered %s, want a redirect: %s", resp.Status, firstNotice(resp.Text))
	}
	list := c.Page(t, "contacts.list", url.Values{"book": {Here + BooksOf(User) + "people/"}})
	if !strings.Contains(list, "Ada") {
		t.Errorf("the copy holds no card")
	}
	if again := c.Page(t, "contacts.list", url.Values{"book": {Here + friends}}); !strings.Contains(again, "Ada") {
		t.Errorf("the source book lost its card")
	}
}

// A copy goes to another account as to the same one's place.
func TestACalendarIsCopiedToAnotherAccount(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	personal := c.CreateCalendar(t, "Personal", "events")
	a.Put(t, personal+"one.ics", "text/calendar", Event("one", "One"))
	c.SignIn(t, User2)

	form := url.Values{"to": {"new:" + User2 + "|here"}, "name": {"Their copy"}}
	resp := c.Post(t, "calendar.collection.copy", form, Here+personal, url.Values{"account": {User}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the copy to another account answered %s: %s", resp.Status, firstNotice(resp.Text))
	}
	if at := resp.Header.Get("Location"); !strings.Contains(at, "account="+User2) {
		t.Errorf("the copy did not land on the other account's page: %s", at)
	}
	theirs := c.Page(t, "calendar.collection", Here+CalendarsOf(User2)+"their-copy/", url.Values{"account": {User2}})
	if !strings.Contains(theirs, "1 event") {
		t.Errorf("the other account's copy holds no event")
	}
	if mine := c.Page(t, "calendar.collection", Here+personal, url.Values{"account": {User}}); !strings.Contains(mine, "1 event") {
		t.Errorf("the source lost its event")
	}
}

// The source itself is never a destination, however the form names it.
func TestTheSourceIsNeverADestination(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	personal := c.CreateCalendar(t, "Personal", "both")
	a.Put(t, personal+"one.ics", "text/calendar", Event("one", "One"))

	form := url.Values{"to": {User + "|" + Here + personal}}
	resp := c.Post(t, "calendar.collection.copy", form, Here+personal)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("a self-copy answered %s: %s", resp.Status, firstNotice(resp.Text))
	}
	if own := c.Page(t, "calendar.collection", Here+personal); !strings.Contains(own, "1 event") {
		t.Errorf("the source changed after a refused self-copy: %q", Between(own, "Holds", "<"))
	}
}

// A forged destination is refused: an account the browser is not signed in to, a place it
// has no source for, and a collection that does not hold the source's kinds.
func TestForgedDestinationsAreRefused(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	personal := c.CreateCalendar(t, "Personal", "both")
	chores := c.CreateCalendar(t, "Chores", "tasks")
	a.Put(t, personal+"one.ics", "text/calendar", Event("one", "One"))

	for _, to := range []string{
		"stranger@test.localdomain|" + Here + CalendarsOf(User) + "personal/",
		"new:" + User + "|nowhere",
		User + "|" + Here + chores,
	} {
		form := url.Values{"to": {to}, "name": {"Sneak"}, "color": {"#2255aa"}}
		resp := c.Post(t, "calendar.collection.copy", form, Here+personal)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("the forged destination %q answered %s: %s", to, resp.Status, firstNotice(resp.Text))
		}
	}
	if own := c.Page(t, "calendar.collection", Here+personal); !strings.Contains(own, "1 event") {
		t.Errorf("the source changed under a refused copy: %q", Between(own, "Holds", "<"))
	}
	// No refusal made a collection either.
	if list := strings.ToLower(c.Page(t, "calendar.month")); strings.Contains(list, "sneak") {
		t.Errorf("a refused copy left a collection behind")
	}
}

// An empty source, whichever kind says it of nothing, is no copy and no failed save.
func TestAnEmptySourceIsNoCopy(t *testing.T) {
	t.Parallel()
	_, c := SignedIn(t, User)
	empty := c.CreateCalendar(t, "Nothing", "both")
	friends := c.CreateBook(t, "Emptybook")

	for _, kind := range []struct{ route, src string }{
		{"calendar.collection.copy", Here + empty},
		{"contacts.book.copy", Here + friends},
	} {
		form := url.Values{"to": {"new:" + User + "|here"}, "name": {"Copy"}, "color": {"#2255aa"}}
		resp := c.Post(t, kind.route, form, kind.src)
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("copying the empty %s answered %s: %s", kind.route, resp.Status, firstNotice(resp.Text))
		}
		page := c.Follow(t, resp.Header.Get("Location"))
		notice := NoticeBar(page)
		if !strings.Contains(notice, "The collection is empty.") || strings.Contains(notice, "Copied") {
			t.Errorf("the empty %s's copy says %q", kind.route, notice)
		}
	}
}

// The form's own refusals: no destination, no name, a name a local place cannot hold.
func TestTheFormsRefusals(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	personal := c.CreateCalendar(t, "Personal", "both")
	a.Put(t, personal+"one.ics", "text/calendar", Event("one", "One"))

	for _, form := range []url.Values{
		{"to": {""}, "name": {"Backup"}},
		{"to": {"new:" + User + "|here"}, "name": {""}},
		{"to": {"new:" + User + "|here"}, "name": {"a/b"}},
	} {
		resp := c.Post(t, "calendar.collection.copy", form, Here+personal)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("the form %v answered %s: %s", form, resp.Status, firstNotice(resp.Text))
		}
	}
	// No refusal made a collection either.
	if list := strings.ToLower(c.Page(t, "calendar.month")); strings.Contains(list, "backup") {
		t.Errorf("a refused copy left a collection behind")
	}
}

// firstNotice is the page's refusal line for a failed POST's answer.
func firstNotice(page string) string {
	if n := NoticeBar(page); n != "" {
		return n
	}
	joined := strings.Join(strings.Fields(page), " ")
	return joined[:min(len(joined), 300)]
}

// extractOptions are the copy form's destination values.
func extractOptions(page string) []string {
	re := regexp.MustCompile(`<option value="([^"]*)"`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(page, -1) {
		out = append(out, m[1])
	}
	return out
}
