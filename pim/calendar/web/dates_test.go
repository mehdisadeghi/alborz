package web_test

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
	"git.mehdix.org/alborz/pim/calendar"
)

func dated(uid, name, lines string) string {
	return "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:" + name + "\r\n" + lines + "END:VCARD\r\n"
}

// datesOf is the path of the calendar of an account's contacts' dates.
func datesOf(account string) string { return calendar.DatesCalendar(account, "").Path }

// eventRow is the list's row that names text, or "".
func eventRow(page, text string) string {
	for _, row := range strings.Split(page, `<div class="event-row `)[1:] {
		row, _, _ = strings.Cut(row, "</main>")
		if strings.Contains(row, text) {
			return row
		}
	}
	return ""
}

// A birthday counted in Solar Hijri comes round on the day that calendar gives it, which the Gregorian
// leap years move: Farvardin 1 lands on 20 March in the years the Gregorian calendar has a leap day.
func TestASolarHijriBirthdayComesRoundOnItsOwnDay(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	book := c.CreateBook(t, "People")
	a.Put(t, book+"parvin.vcf", "text/vcard", dated("parvin", "Parvin Etesami", "BDAY;CALSCALE=PERSIAN:13680101\r\n"))
	title := "🎂 Parvin Etesami (1368)"
	for _, tc := range []struct{ page, day string }{
		{"2024-03", "2024-03-20"}, {"2025-03", "2025-03-21"}, {"2026-03", "2026-03-21"},
	} {
		page := html.UnescapeString(c.Page(t, "calendar.month", month(tc.page)))
		if !strings.Contains(page, `title="`+title+`" aria-describedby="month-day-`+tc.day+`"`) {
			t.Errorf("the month %s does not hold the birthday on %s", tc.page, tc.day)
		}
	}
}

func month(page string) url.Values { return url.Values{"month": {page}} }

// A contact's dates are a calendar of their own: on the month, the agenda and the day, each named for
// the person and the occasion, counted in years where the card names one, and leading to the contact.
func TestContactsDatesAreDrawnAsACalendar(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	c.CreateCalendar(t, "Plans", "")
	book := c.CreateBook(t, "People")
	a.Put(t, book+"parvin.vcf", "text/vcard", dated("parvin", "Parvin Etesami", "BDAY:19850412\r\n"))
	a.Put(t, book+"forugh.vcf", "text/vcard", dated("forugh", "Forugh Farrokhzad", "BDAY:--0414\r\nANNIVERSARY:20090408\r\n"+
		"item1.X-ABDATE:2001-04-20\r\nitem1.X-ABLabel:Graduation\r\n"))
	a.Put(t, book+"plain.vcf", "text/vcard", dated("plain", "Sohrab Sepehri", ""))

	// No age is counted; the year the card names stands beside the name, and the mark names the day.
	titles := []string{
		"🎂 Parvin Etesami (1985)",
		"🎂 Forugh Farrokhzad",
		"🥂 Forugh Farrokhzad (2009)",
		T(t, "calendar.contactdate", "Forugh Farrokhzad", "Graduation") + " (2001)",
	}
	contact := html.EscapeString(a.Path("contacts.contact", Here+book+"parvin.vcf", url.Values{"account": {User}}))
	for name, query := range map[string]url.Values{
		"the month": month("2026-04"), "the agenda": {"month": {"2026-04"}, "view": {"list"}},
		"the agenda by day": {"month": {"2026-04"}, "view": {"list"}, "group": {"day"}},
	} {
		page := c.Page(t, "calendar.month", query)
		for _, title := range titles {
			if !strings.Contains(html.UnescapeString(page), title) {
				t.Errorf("%s does not hold %q", name, title)
			}
		}
		if strings.Contains(page, "Sohrab") {
			t.Errorf("%s holds a contact that names no date", name)
		}
		// A date's title opens the contact, the card being the thing itself; a month cell does the same.
		if !strings.Contains(page, `href="`+contact+`&amp;from=`) {
			t.Errorf("%s does not open the contact at %s", name, contact)
		}
		if !strings.Contains(Between(page, `<aside id="page-rail">`, "</aside>"), ">"+T(t, "calendar.contactdates")+"<") {
			t.Errorf("the rail of %s does not list the contacts' dates", name)
		}
		// The rail marks the dates as drawn from the address books, not a calendar a server keeps.
		if rail := Between(page, `<aside id="page-rail">`, "</aside>"); !strings.Contains(rail, `title="`+T(t, "calendar.contactdatesmark")+`"`) {
			t.Errorf("the rail of %s marks no drawn collection:\n%s", name, rail)
		}
	}
	day := c.Page(t, "calendar.day", url.Values{"date": {"2026-04-12"}})
	if row := eventRow(day, "Parvin Etesami"); !strings.Contains(html.UnescapeString(row), titles[0]) || !strings.Contains(row, T(t, "calendar.allday")) ||
		!strings.Contains(row, ">"+T(t, "calendar.contactdates")+"<") {
		t.Errorf("the day of the birthday does not hold it as an all-day row of the contacts' dates:\n%s", row)
	}
	if day := c.Page(t, "calendar.day", url.Values{"date": {"2026-04-13"}}); strings.Contains(day, "Parvin Etesami") {
		t.Errorf("the day after the birthday holds it")
	}
	// The page the row leads to goes back to the list it came from.
	if page := c.Follow(t, html.UnescapeString(Between(eventRow(day, "Parvin Etesami"), `href="`, `"`))); !strings.Contains(page, "Parvin Etesami") ||
		!strings.Contains(page, html.EscapeString(a.Path("calendar.day", url.Values{"date": {"2026-04-12"}}))) {
		t.Errorf("the row's link does not open the contact with the way back to the day")
	}
	// None before the year the card names.
	if page := c.Page(t, "calendar.month", month("1984-04")); strings.Contains(page, "Parvin Etesami") || !strings.Contains(page, "Forugh Farrokhzad") {
		t.Errorf("April 1984 holds a birthday of 1985, or lacks the one with no year")
	}
	// Digits are the language's.
	fa := c.Page(t, "calendar.month", url.Values{"month": {"2026-04"}, "lang": {"fa"}})
	if want := "🎂 Parvin Etesami (۱۹۸۵)"; !strings.Contains(fa, want) {
		t.Errorf("the Persian month does not hold %q with its Persian year", want)
	}
	// A search finds a date where it next falls.
	if found := c.Page(t, "calendar.search", url.Values{"query": {"Graduation"}}); !strings.Contains(found, "Forugh Farrokhzad") || strings.Contains(found, "Parvin Etesami") {
		t.Errorf("a search for a labelled date does not find it alone")
	}
}

// A date falls on its day every year: across the new year under the year it falls in, and the leap day
// on 28 February where the year has none.
func TestContactsDatesFallEveryYear(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	book := c.CreateBook(t, "People")
	a.Put(t, book+"jan.vcf", "text/vcard", dated("jan", "Simin Daneshvar", "BDAY:19210103\r\n"))
	a.Put(t, book+"leap.vcf", "text/vcard", dated("leap", "Nima Yooshij", "BDAY:18960229\r\n"))

	// December's grid ends in the first days of January.
	if page := html.UnescapeString(c.Page(t, "calendar.month", month("2025-12"))); !strings.Contains(page, "🎂 Simin Daneshvar (1921)") {
		t.Errorf("December 2025 does not hold the birthday of 3 January")
	}
	for date, held := range map[string]bool{"2026-02-28": true, "2026-03-01": false, "2028-02-29": true, "2028-02-28": false} {
		if got := strings.Contains(c.Page(t, "calendar.day", url.Values{"date": {date}}), "Nima Yooshij"); got != held {
			t.Errorf("%s holds the leap day's birthday: %v, want %v", date, got, held)
		}
	}
	if page := html.UnescapeString(c.Page(t, "calendar.day", url.Values{"date": {"2026-02-28"}})); !strings.Contains(page, "🎂 Nima Yooshij (1896)") {
		t.Errorf("28 February 2026 does not hold the leap day's birthday")
	}
	// The day is the Gregorian one whatever calendar the reader counts in: 3 January 2026 is 13 Dey 1404.
	c.Post(t, "settings.profile", url.Values{"calendar": {"shcal"}, "secondary": {""}})
	if page := html.UnescapeString(c.Page(t, "calendar.month", month("1404-10"))); !strings.Contains(page, "🎂 Simin Daneshvar (1921)") ||
		!strings.Contains(page, `aria-describedby="month-day-2026-01-03"`) {
		t.Errorf("Dey 1404 does not hold the birthday of 3 January 2026")
	}
}

// The rail shows and hides the calendar as it does a collection, shown until hidden, and its page
// keeps its colour.
func TestContactsDatesAreShownHiddenAndColoured(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	plans, work := Here+c.CreateCalendar(t, "Plans", ""), Here+c.CreateCalendar(t, "Work", "")
	dates := datesOf(User)
	shown := func() bool {
		return strings.Contains(c.Page(t, "calendar.month", month("2026-04")), "Parvin Etesami")
	}
	choose := func(ticked ...string) {
		t.Helper()
		form := url.Values{"shown": {plans, work, dates}, "cal": ticked}
		if _, listed := c.Listed(t)[dates]; !listed {
			form["shown"] = []string{plans, work}
		}
		if resp := c.Post(t, "calendar.month", form, url.Values{"account": {User}}); resp.StatusCode >= 400 {
			t.Fatalf("choosing the calendars answered %s", resp.Status)
		}
	}
	// A choice made before there were dates did not choose to hide them.
	choose(plans)
	book := c.CreateBook(t, "People")
	a.Put(t, book+"parvin.vcf", "text/vcard", dated("parvin", "Parvin Etesami", "BDAY:19850412\r\n"))
	if !shown() {
		t.Fatalf("the contacts' dates are not shown until hidden")
	}
	choose(plans)
	if shown() {
		t.Errorf("the contacts' dates are drawn after their tick was cleared")
	}
	rail := Between(c.Page(t, "calendar.month", month("2026-04")), `<aside id="page-rail">`, "</aside>")
	if tick := Between(rail, `name="cal" value="`+dates+`"`, ">"); !strings.Contains(rail, `name="cal" value="`+dates+`"`) || strings.Contains(tick, "checked") {
		t.Errorf("the rail does not list the hidden calendar unticked")
	}
	// Narrowed to, it is drawn whatever its tick, as a collection is.
	if page := c.Page(t, "calendar.month", url.Values{"month": {"2026-04"}, "cal": {dates}, "account": {User}}); !strings.Contains(page, "Parvin Etesami") {
		t.Errorf("the page narrowed to the hidden calendar does not draw it")
	}
	choose(plans, dates)
	if !shown() {
		t.Errorf("the contacts' dates are not drawn after their tick was set again")
	}
	if page := c.Page(t, "calendar.month", month("2026-04")); !strings.Contains(page, `name="cal" value="`+plans+`" checked`) ||
		strings.Contains(page, `name="cal" value="`+work+`" checked`) {
		t.Errorf("choosing the contacts' dates changed the choice of the collections")
	}

	edit := []any{dates, url.Values{"account": {User}}}
	if page := c.Page(t, "calendar.collection", edit...); !strings.Contains(page, `name="color"`) || strings.Contains(page, `name="name"`) ||
		strings.Contains(page, T(t, "collection.deletetitle")) || strings.Contains(page, T(t, "collection.exporttitle")) {
		t.Errorf("the page of the contacts' dates is not its colour alone")
	}
	if resp := c.Post(t, "calendar.collection", url.Values{"color": {"#aa3311"}}, edit...); resp.StatusCode != http.StatusFound {
		t.Fatalf("colouring the contacts' dates answered %s", resp.Status)
	}
	if page := c.Page(t, "calendar.month", month("2026-04")); !strings.Contains(page, `style="background:#aa3311"`) || !strings.Contains(page, `style="accent-color:#aa3311"`) {
		t.Errorf("the month does not draw the contacts' dates in the colour chosen")
	}
	if resp := c.Post(t, "calendar.collection", url.Values{"color": {"red; x"}}, edit...); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a colour that is none answered %s", resp.Status)
	}
}

// Each account's dates are its own calendar: the merged page draws every account's, an account's page its own.
func TestContactsDatesInMergedAndSingleScope(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	c.SignIn(t, User2)
	c.CreateCalendar(t, "Plans", "")
	book := c.CreateBook(t, "People")
	a.Put(t, book+"parvin.vcf", "text/vcard", dated("parvin", "Parvin Etesami", "BDAY:19850412\r\n"))
	if resp := c.Post(t, "contacts.books.create", url.Values{"place": {User2 + "|here"}, "name": {"Family"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("creating the second account's book answered %s", resp.Status)
	}
	other := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:forugh\r\nFN:Forugh Farrokhzad\r\nBDAY:1934-04-29\r\nEND:VCARD\r\n"
	if resp := c.Upload(t, "contacts.book.import", url.Values{}, []File{{Field: "file", Name: "forugh.vcf", Type: "text/vcard", Body: strings.NewReader(other)}},
		Here+BooksOf(User2)+"family/", url.Values{"account": {User2}}); resp.StatusCode >= 400 {
		t.Fatalf("importing the second account's card answered %s", resp.Status)
	}
	for scope, want := range map[string][2]bool{"": {true, true}, User: {true, false}, User2: {false, true}} {
		query := url.Values{"month": {"2026-04"}, "view": {"list"}}
		if scope != "" {
			query.Set("account", scope)
		}
		page := c.Page(t, "calendar.month", query)
		if got := [2]bool{eventRow(page, "Parvin Etesami") != "", eventRow(page, "Forugh Farrokhzad") != ""}; got != want {
			t.Errorf("the agenda of %q holds the first and second account's birthday: %v, want %v", scope, got, want)
		}
		rail := Between(page, `<aside id="page-rail">`, "</aside>")
		if n := strings.Count(rail, ">"+T(t, "calendar.contactdates")+"<"); n != 2 {
			t.Errorf("the rail of %q lists the contacts' dates %d times, want once per account", scope, n)
		}
	}
	// Narrowed to one account's dates, the other's are not marked.
	page := c.Page(t, "calendar.month", url.Values{"month": {"2026-04"}, "cal": {datesOf(User2)}, "account": {User2}})
	if rail := Between(page, `<aside id="page-rail">`, "</aside>"); strings.Count(rail, `aria-current="true"`) != 1 || !strings.Contains(page, "Forugh Farrokhzad") || strings.Contains(page, "Parvin Etesami") {
		t.Errorf("the page narrowed to the second account's dates marks or draws another's")
	}
}

// Nothing is written to the calendar, it is no place to file an event, and nothing serves or exports it.
func TestContactsDatesAreReadOnly(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	plans := c.CreateCalendar(t, "Plans", "")
	a.Put(t, plans+"review.ics", "text/calendar", Event("review", "Review"))
	book := c.CreateBook(t, "People")
	a.Put(t, book+"parvin.vcf", "text/vcard", dated("parvin", "Parvin Etesami", "BDAY:19850915\r\n"))
	dates := datesOf(User)
	list := c.Page(t, "calendar.month", url.Values{"month": {"2026-09"}, "view": {"list"}})
	if row := eventRow(list, "Review"); !strings.Contains(row, `name="paths"`) || !strings.Contains(row, a.Path("calendar.event.color", Here+plans+"review.ics")) {
		t.Fatalf("the stored event's row has no checkbox or star to compare with:\n%s", row)
	}
	row := eventRow(list, "Parvin Etesami")
	if row == "" || strings.Contains(row, `name="paths"`) || strings.Contains(row, "<form") || strings.Contains(row, "data-swipe-kind") {
		t.Errorf("the birthday's row can be selected, starred or swiped:\n%s", row)
	}
	if !strings.Contains(row, `class="event-select list-checkbox list-cell"`) {
		t.Errorf("the birthday's row does not keep the checkbox's cell, so its columns shift:\n%s", row)
	}
	// No form offers it as a place.
	for name, page := range map[string]string{
		"the quick add": list, "the new event form": c.Page(t, "calendar.event.create"),
		"the copy form": c.Page(t, "calendar.event.copy", Here+plans+"review.ics"), "the move form": c.Page(t, "calendar.event.move", Here+plans+"review.ics"),
		"the import form": c.Page(t, "calendar.import"),
	} {
		if strings.Contains(page, `value="`+User+`|`+dates) || strings.Contains(page, `value="`+dates) && !strings.Contains(page, `name="cal" value="`+dates) {
			t.Errorf("%s offers the contacts' dates as a destination", name)
		}
	}
	if resp := c.Post(t, "calendar.event.create", url.Values{"summary": {"Party"}, "calendar": {User + "|" + dates},
		"allday": {"on"}, "start_date": {"2026-09-15"}, "end_date": {"2026-09-15"}}); resp.StatusCode == http.StatusFound {
		t.Errorf("an event was filed in the contacts' dates: %s", resp.Status)
	}
	// The month's file holds what the calendars hold.
	if resp := c.Get(t, "calendar.month.export", month("2026-09")); !strings.Contains(resp.Text, "SUMMARY:Review") || strings.Contains(resp.Text, "Parvin") {
		t.Errorf("the month's export lacks the stored event or holds the birthday:\n%s", resp.Text)
	}
	if resp := c.Get(t, "calendar.exportall"); resp.StatusCode != http.StatusOK || !strings.Contains(resp.Text, "Plans.ics") || strings.Contains(resp.Text, T(t, "calendar.contactdates")+".ics") {
		t.Errorf("the file of every calendar answered %s, or lacks the stored calendar, or holds the contacts' dates", resp.Status)
	}
	// It has no file, no objects and no page but its colour's.
	object := dates + strings.TrimPrefix(Here+book, "/") + "parvin.vcf"
	for name, resp := range map[string]*Response{
		"its export":          c.Get(t, "calendar.collection.export", dates),
		"its deletion":        c.Post(t, "calendar.collection.delete", url.Values{}, dates),
		"its import":          c.Upload(t, "calendar.collection.import", url.Values{}, []File{{Field: "file", Name: "e.ics", Type: "text/calendar", Body: strings.NewReader(Event("e", "E"))}}, dates),
		"its sharing":         c.Post(t, "calendar.collection.share", url.Values{"to": {User2}}, dates),
		"a date's event page": c.Get(t, "calendar.event", object),
		"a date's raw object": c.Get(t, "calendar.event.raw", object),
		"a date's edit form":  c.Get(t, "calendar.event.update", object),
		"a date's copy form":  c.Get(t, "calendar.event.copy", object),
		"a date's deletion":   c.Post(t, "calendar.event.delete", url.Values{}, object),
		"a date's star":       c.Post(t, "calendar.event.color", url.Values{"color": {"red"}}, object),
	} {
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s answered %s, want 404", name, resp.Status)
		}
	}
	// A selection that names one is refused in a notice.
	if resp := c.Post(t, "calendar.events.delete", url.Values{"paths": {User + "|" + object}}); resp.StatusCode != http.StatusFound {
		t.Errorf("deleting a selection that names a date answered %s", resp.Status)
	} else if page := c.Follow(t, resp.Header.Get("Location")); Says(t, page, "notice.eventsdeleted", 1) {
		t.Errorf("deleting a selection that names a date says it was deleted")
	}
	if page := c.Page(t, "calendar.month", month("2026-09")); !strings.Contains(page, "Parvin Etesami") {
		t.Errorf("the birthday is gone after what was tried on it")
	}
	if card := a.DAV(t, http.MethodGet, book+"parvin.vcf", nil, "").Text; !strings.Contains(card, "BDAY:19850915") {
		t.Errorf("the card changed:\n%s", card)
	}
	// A DAV client is told of no such calendar.
	listed := a.DAV(t, "PROPFIND", CalendarsOf(User), map[string]string{"Depth": "1", "Content-Type": "application/xml"},
		`<propfind xmlns="DAV:"><prop><displayname/></prop></propfind>`).Text
	if !strings.Contains(listed, "Plans") || strings.Contains(listed, T(t, "calendar.contactdates")) || strings.Contains(listed, "contact-dates") {
		t.Errorf("the DAV server lists the contacts' dates among the calendars:\n%s", listed)
	}
}

// The calendar is drawn from the cards as they are: one changed or removed by another device, a book
// hidden on the contacts' rail and a book on another server each show on the next page.
func TestContactsDatesFollowTheCards(t *testing.T) {
	t.Parallel()
	remote := DAVBooks + "team/"
	d := DAV(t, Book(remote, "Team"), Object(remote+"simin.vcf", dated("simin", "Simin Daneshvar", "BDAY:19210428\r\n")))
	a, c := SignedIn(t, User, WithDAV(d))
	c.CreateCalendar(t, "Plans", "")
	book := c.CreateBook(t, "People")
	held := func(name string) bool {
		return strings.Contains(c.Page(t, "calendar.month", month("2026-04")), name)
	}
	if held("Parvin Etesami") || !held("Simin Daneshvar") {
		t.Fatalf("April holds a birthday no card names, or lacks the one of the book on the domain's server")
	}
	a.Put(t, book+"parvin.vcf", "text/vcard", dated("parvin", "Parvin Etesami", "BDAY:19850412\r\n"))
	if !held("Parvin Etesami") {
		t.Errorf("a card another device added is not drawn")
	}
	if resp := a.DAV(t, http.MethodPut, book+"parvin.vcf", map[string]string{"Content-Type": "text/vcard"}, dated("parvin", "Parvin Etesami", "BDAY:19850512\r\n")); resp.StatusCode >= 300 {
		t.Fatalf("changing the card answered %s", resp.Status)
	}
	if held("Parvin Etesami") || !strings.Contains(c.Page(t, "calendar.month", month("2026-05")), "Parvin Etesami") {
		t.Errorf("a birthday another device moved to May is still drawn in April, or not in May")
	}
	// The contact's own form writes the card.
	edit := c.Page(t, "contacts.contact.edit", Here+book+"parvin.vcf")
	if !strings.Contains(edit, `value="1985-05-12"`) {
		t.Fatalf("the contact's form does not hold the birthday")
	}
	if resp := c.Post(t, "contacts.contact.edit", url.Values{"fn": {"Parvin Etesami"}, "bday": {"1985-04-20"}, "bday-calendar": {"gregorian"}}, Here+book+"parvin.vcf"); resp.StatusCode != http.StatusFound {
		t.Fatalf("saving the contact answered %s", resp.Status)
	}
	if !held("Parvin Etesami") {
		t.Errorf("a birthday the contact's form moved to April is not drawn there")
	}
	// The books the reader hides are not read for dates.
	if resp := c.Post(t, "contacts.list", url.Values{"shown": {Here + book, d.At() + remote}, "book": {d.At() + remote}}, url.Values{"account": {User}}); resp.StatusCode >= 400 {
		t.Fatalf("hiding the book answered %s", resp.Status)
	}
	if held("Parvin Etesami") || !held("Simin Daneshvar") {
		t.Errorf("the dates of a hidden book are drawn, or those of a shown one are not")
	}
	// The copy of the remote book follows its server at the next sync.
	d.Apply(Object(remote+"simin.vcf", dated("simin", "Simin Daneshvar", "BDAY:19210528\r\n")), SyncToken("2"))
	if resp := c.Post(t, "contacts.refresh", url.Values{}); resp.StatusCode >= 400 {
		t.Fatalf("refreshing the contacts answered %s", resp.Status)
	}
	if held("Simin Daneshvar") {
		t.Errorf("a birthday its server moved to May is still drawn in April")
	}
	if resp := a.DAV(t, http.MethodDelete, book+"parvin.vcf", nil, ""); resp.StatusCode >= 300 {
		t.Fatalf("deleting the card answered %s", resp.Status)
	}
	if page := c.Page(t, "calendar.month", month("2026-05")); !strings.Contains(page, "Simin Daneshvar") {
		t.Errorf("May lacks the birthday its server moved there")
	}
}

// With no copy kept, every page asks the server, which may answer with cards the query did not ask for.
func TestContactsDatesWithoutACache(t *testing.T) {
	t.Parallel()
	remote := DAVBooks + "team/"
	d := DAV(t, Calendar(DAVHome+"work/", "Work"), Book(remote, "Team"),
		Object(remote+"simin.vcf", dated("simin", "Simin Daneshvar", "BDAY:19210428\r\n")), Object(remote+"plain.vcf", dated("plain", "Sohrab Sepehri", "")))
	_, c := SignedIn(t, User, WithDAV(d), NoCache())
	if page := c.Page(t, "calendar.month", month("2026-04")); !strings.Contains(page, "Simin Daneshvar") || strings.Contains(page, "Sohrab") {
		t.Fatalf("April lacks the birthday, or holds a contact with none")
	}
	d.Apply(Object(remote+"simin.vcf", dated("simin", "Simin Daneshvar", "BDAY:19210528\r\n")))
	if page := c.Page(t, "calendar.month", month("2026-04")); strings.Contains(page, "Simin Daneshvar") {
		t.Errorf("a birthday its server moved is still drawn where it was")
	}
}
