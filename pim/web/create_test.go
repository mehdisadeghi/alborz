package web_test

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// places are the values of a create form's one picker.
func places(t *testing.T, form string) []string {
	t.Helper()
	if strings.Contains(form, `name="account"`) {
		t.Error("the form asks for the account apart from the place")
	}
	picker := regexp.MustCompile(`(?s)<select[^>]*name="place"[^>]*>(.*?)</select>`).FindStringSubmatch(form)
	if picker == nil {
		t.Fatal("the form has no picker of places")
	}
	var out []string
	for _, m := range regexp.MustCompile(`<option value="([^"]+)"`).FindAllStringSubmatch(picker[1], -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

// A collection made from a rail goes where the form's one picker says and shows where the reader lands; a
// form sent without a place it had to ask for comes back saying so, the name kept.
// landsOn checks a made collection lands on the list narrowed to it, in the account that keeps it, and
// returns the address the reader lands on.
func landsOn(t *testing.T, resp *Response, list, account, coll string) string {
	t.Helper()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("making answered %s", resp.Status)
	}
	at := resp.Header.Get("Location")
	u, err := url.Parse(at)
	if err != nil || u.Path != list || u.Query().Get("account") != account {
		t.Fatalf("lands on %s, want %s in %s", at, list, account)
	}
	if !slices.ContainsFunc(u.Query()["book"], func(v string) bool { return v == coll }) &&
		!slices.ContainsFunc(u.Query()["cal"], func(v string) bool { return v == coll }) {
		t.Fatalf("lands on %s, which does not narrow to %s", at, coll)
	}
	return at
}

// marked says the rail marks the collection, the row a narrowed list marks.
func marked(t *testing.T, page, coll string) bool {
	t.Helper()
	rail := Between(page, `<aside id="page-rail">`, `</aside>`)
	for row := range strings.SplitSeq(rail, `class="filter-row active"`) {
		if strings.Contains(row, coll+"&quot;") || strings.Contains(row, coll+`"`) {
			return true
		}
	}
	return false
}

func TestANewCollectionShowsWhereTheReaderLands(t *testing.T) {
	t.Parallel()
	for _, k := range []struct {
		name, list, link, page string
		home, remote           string
		// shown is the list a collection the remote server made shows in: the test server makes every
		// calendar one of events and tasks, and every address book one it lists.
		shown string
	}{
		{"task list", "calendar.tasks", "tasks.newlist", "calendar.collection", CalendarsOf(User2), DAVHome, "calendar.tasks"},
		{"journal", "calendar.journal", "journal.newjournal", "calendar.collection", CalendarsOf(User2), DAVHome, "calendar.month"},
		{"calendar", "calendar.month", "calendar.newcalendar", "calendar.collection", CalendarsOf(User2), DAVHome, "calendar.month"},
		{"address book", "contacts.list", "contacts.newbook", "contacts.book", BooksOf(User2), DAVBooks, "contacts.list"},
	} {
		t.Run(k.name, func(t *testing.T) {
			d := DAV(t, Calendar(DAVHome+"personal/", "Personal"), Book(DAVBooks+"people/", "People"))
			a, c := SignedIn(t, User, WithDAV(d))
			c.SignIn(t, User2)
			// The form is the one the rail's own link opens.
			open := func(scope url.Values) (list, form string) {
				t.Helper()
				list = a.Path(k.list, scope)
				link := regexp.MustCompile(`<a id="[^"]*" href="([^"]+)" class="aside-create[^"]*">` + regexp.QuoteMeta(T(t, k.link)) + `</a>`).FindStringSubmatch(c.Follow(t, list))
				if link == nil {
					t.Fatalf("the rail of %s has no link to the form", list)
				}
				return list, html.UnescapeString(link[1])
			}

			list, form := open(nil)
			page := c.Follow(t, form)
			offered := places(t, page)
			for _, want := range []string{User + "|here", User + "|domain", User2 + "|here", User2 + "|domain"} {
				if n := strings.Count(strings.Join(offered, "\n")+"\n", want+"\n"); n != 1 {
					t.Errorf("the picker offers %q %d times among %q", want, n, offered)
				}
			}
			if chosen := SelectedValue(page, "place"); chosen != "" {
				t.Errorf("among every account the picker starts on %q, want the question", chosen)
			}
			resp := c.PostTo(t, form, url.Values{"name": {"Unplaced"}, "color": {"#22aa55"}, "place": {""}})
			if resp.StatusCode != http.StatusUnprocessableEntity || !Says(t, NoticeBar(resp.Text), "form.destinationneeded") || !strings.Contains(resp.Text, `value="Unplaced"`) {
				t.Errorf("sent with no place the form answered %s, notice %q", resp.Status, NoticeBar(resp.Text))
			}
			resp = c.PostTo(t, form, url.Values{"name": {"Groceries"}, "color": {"#22aa55"}, "place": {User2 + "|here"}})
			landed := landsOn(t, resp, list, User2, Here+k.home+"groceries/")
			if page := c.Follow(t, landed); !strings.Contains(NoticeBar(page), "Groceries") || !marked(t, page, Here+k.home+"groceries/") {
				t.Errorf("the second account's new %s is not marked where the reader lands: %q", k.name, NoticeBar(page))
			}

			// In one account's list the picker starts on that account's default place, and what is made lands there.
			_, form = open(url.Values{"account": {User2}})
			page = c.Follow(t, form)
			if chosen := SelectedValue(page, "place"); chosen != User2+"|domain" {
				t.Fatalf("in the second account's list the picker starts on %q", chosen)
			}
			resp = c.PostTo(t, form, url.Values{"name": {"Errands"}, "color": {"#22aa55"}, "place": {User2 + "|domain"}})
			if k.shown == "" {
				if resp.StatusCode != http.StatusUnprocessableEntity || !Says(t, NoticeBar(resp.Text), "form.collectionnotlisted", "Errands") || !strings.Contains(resp.Text, `value="Errands"`) {
					t.Errorf("a collection the server does not list answered %s, notice %q", resp.Status, NoticeBar(resp.Text))
				}
				return
			}
			at := landsOn(t, resp, a.Path(k.shown), User2, d.At()+k.remote+"errands/")
			if page := c.Follow(t, at); !strings.Contains(NoticeBar(page), "Errands") || !marked(t, page, d.At()+k.remote+"errands/") {
				t.Errorf("the new %s is not marked where the reader lands: %q", k.name, NoticeBar(page))
			}

			// Another account's place chosen in one account's list lands in the other's, where it shows.
			resp = c.PostTo(t, form, url.Values{"name": {"Away"}, "color": {"#22aa55"}, "place": {User + "|here"}})
			landsOn(t, resp, a.Path(k.list), User, Here+strings.ReplaceAll(k.home, User2, User)+"away/")
		})
	}
}

// The list's New hands the list to the form as next, so the form opens on the collection the reader was
// looking at, not on the first of the account.
func TestANewFormOpensOnTheCollectionTheListIsNarrowedTo(t *testing.T) {
	t.Parallel()
	for _, k := range []struct {
		list, label, field, picker, home, holds string
	}{
		{"contacts.list", "contacts.new", "book", "addressbook", BooksOf(User), ""},
		{"calendar.month", "calendar.new", "cal", "calendar", CalendarsOf(User), "events"},
		{"calendar.tasks", "tasks.new", "cal", "calendar", CalendarsOf(User), "tasks"},
		{"calendar.journal", "journal.new", "cal", "calendar", CalendarsOf(User), "journal"},
	} {
		t.Run(k.list, func(t *testing.T) {
			a, c := SignedIn(t, User)
			made := func(name string) string {
				t.Helper()
				if k.holds == "" {
					return c.CreateBook(t, name)
				}
				return c.CreateCalendar(t, name, k.holds)
			}
			made("Aaa")
			second := made("Zzz")

			list := a.Path(k.list, url.Values{k.field: {Here + second}})
			link := regexp.MustCompile(`<a class="icon-button" href="([^"]+)" title="` + regexp.QuoteMeta(T(t, k.label)) + `"`).FindStringSubmatch(c.Follow(t, list))
			if link == nil {
				t.Fatalf("the toolbar of %s has no New link", k.list)
			}
			form := html.UnescapeString(link[1])
			if chosen := SelectedValue(c.Follow(t, form), k.picker); chosen != User+"|"+Here+second {
				t.Fatalf("the form opens on %q, want the collection the list is narrowed to %q", chosen, User+"|"+Here+second)
			}
		})
	}
}
