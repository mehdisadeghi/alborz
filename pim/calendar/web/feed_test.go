package web_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// feed publishes one event today under the summary it holds, with an ETag naming it; down makes it fail.
type feed struct {
	summary           atomic.Value
	down              atomic.Bool
	hits, notModified atomic.Int32
	*httptest.Server
}

func startFeed(t *testing.T) *feed {
	t.Helper()
	f := &feed{}
	f.summary.Store("Feast")
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if f.down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s := f.summary.Load().(string)
		if r.Header.Get("If-None-Match") == `"`+s+`"` {
			f.notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"`+s+`"`)
		w.Write([]byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//EN\r\nX-WR-CALNAME:Hols\r\n" +
			"BEGIN:VEVENT\r\nUID:" + s + "\r\nDTSTART;VALUE=DATE:" + time.Now().UTC().Format("20060102") +
			"\r\nSUMMARY:" + s + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"))
	}))
	t.Cleanup(f.Close)
	return f
}

// subscriber serves an alborz whose outgoing client trusts the feed's certificate, with the calendars
// the options list on its DAV server.
func subscriber(t *testing.T, f *httptest.Server, cals ...DAVOption) (*App, *Client) {
	t.Helper()
	opts := []Option{Guarded(f.Client().Transport)}
	if len(cals) > 0 {
		opts = append(opts, WithDAV(DAV(t, cals...)))
	}
	a := Alborz(t, opts...)
	return a, a.SignIn(t, User)
}

// subscribe follows the feed and returns the calendar the rail then lists, the one it did not list before.
func subscribe(t *testing.T, c *Client, address string) string {
	t.Helper()
	before := c.Listed(t)
	resp := c.Post(t, "calendar.subscribe", url.Values{"address": {address}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("subscribing answered %s", resp.Status)
	}
	var added []string
	for p := range c.Listed(t) {
		if !before[p] {
			added = append(added, p)
		}
	}
	if len(added) != 1 {
		t.Fatalf("subscribing added %v to the rail, want one calendar", added)
	}
	return added[0]
}

// events are the paths of the events the agenda links to.
func events(t *testing.T, a *App, c *Client) []string {
	t.Helper()
	var out []string
	link := regexp.MustCompile(`href="(` + a.Pattern("calendar.event", `%2F[^"?/]+`) + `)`)
	for _, m := range link.FindAllStringSubmatch(c.Page(t, "calendar.month", url.Values{"view": {"list"}}), -1) {
		u, err := url.Parse(m[1])
		if err != nil {
			t.Fatal(err)
		}
		_, values, ok := a.Server.Match(u)
		if !ok {
			t.Fatalf("the agenda's link %s is no route", m[1])
		}
		out = append(out, values["path"])
	}
	return out
}

// A subscription is a calendar kept here, so a phone sees it as one and cannot write to it.
func TestASubscriptionIsAReadOnlyCalendar(t *testing.T) {
	f := startFeed(t)
	a, c := subscriber(t, f.Server)
	path := subscribe(t, c, f.URL+"/f.ics")
	home := Here + CalendarsOf(User)
	if !strings.HasPrefix(path, home) {
		t.Fatalf("the subscription is %s, not a calendar in %s", path, home)
	}
	if !strings.Contains(c.Page(t, "calendar.month"), "Feast") {
		t.Fatal("the month does not show the feed's event")
	}

	onDAV := strings.TrimPrefix(path, Here)
	resp := a.DAV(t, "PROPFIND", onDAV, map[string]string{"Depth": "0", "Content-Type": "application/xml"},
		`<D:propfind xmlns:D="DAV:" xmlns:CS="http://calendarserver.org/ns/"><D:prop>`+
			`<D:displayname/><D:current-user-privilege-set/><CS:source/></D:prop></D:propfind>`)
	if resp.StatusCode != http.StatusMultiStatus || !strings.Contains(resp.Text, "Hols") {
		t.Fatalf("PROPFIND answered %s without the name:\n%s", resp.Status, resp.Text)
	}
	if resp := a.DAV(t, http.MethodPut, onDAV+"mine.ics", map[string]string{"Content-Type": "text/calendar"},
		Event("mine", "Mine")); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a PUT into the subscription answered %s, want 403", resp.Status)
	}
}

// A subscribed calendar is filled from a feed, so the rail lists it after the calendars the reader keeps,
// whatever its name sorts to. When alborz is the reader's server, the subscription is listed with the
// calendars of the same source, so the name order alone puts it among them.
func TestASubscribedCalendarIsListedAfterTheCalendarsTheReaderKeeps(t *testing.T) {
	f := startFeed(t)
	for name, list := range map[string]func() []string{
		// alborz is the reader's server: one source, and the feed's name sorts first.
		"on alborz": func() []string {
			a, c := SignedIn(t, User, WithDAVHere(), Guarded(f.Client().Transport))
			a.Put(t, c.CreateBook(t, "People")+"parvin.vcf", "text/vcard",
				"BEGIN:VCARD\r\nVERSION:4.0\r\nUID:parvin\r\nFN:Parvin\r\nBDAY:19850412\r\nEND:VCARD\r\n")
			c.CreateCalendar(t, "Zest", "")
			c.CreateCalendar(t, "Antler", "")
			subscribe(t, c, f.URL+"/f.ics")
			return railCalendars(t, c)
		},
		// a server of its own: the subscription is kept here, beside the dates calendar.
		"on a server": func() []string {
			a, c := subscriber(t, f.Server, Calendar(DAVHome+"aaa/", "Zest"), Calendar(DAVHome+"bbb/", "Antler"))
			a.Put(t, c.CreateBook(t, "People")+"parvin.vcf", "text/vcard",
				"BEGIN:VCARD\r\nVERSION:4.0\r\nUID:parvin\r\nFN:Parvin\r\nBDAY:19850412\r\nEND:VCARD\r\n")
			subscribe(t, c, f.URL+"/f.ics")
			return railCalendars(t, c)
		},
	} {
		names := list()
		if len(names) < 4 {
			t.Fatalf("the rail on %s lists %v, want two calendars, the dates and the subscription", name, names)
		}
		if names[0] != "Antler" || names[1] != "Zest" {
			t.Errorf("the rail on %s lists the reader's calendars as %v, want them by name first", name, names)
		}
		if names[len(names)-1] != "Hols" {
			t.Errorf("the rail on %s lists %v, want the subscribed calendar last", name, names)
		}
	}
}

// railCalendars are the calendars the rail lists, in the order it lists them.
func railCalendars(t *testing.T, c *Client) []string {
	var out []string
	for _, g := range regexp.MustCompile(`class="filter-name calendar-item"[^>]*title="([^"]*)"`).
		FindAllStringSubmatch(c.Page(t, "calendar.month"), -1) {
		out = append(out, g[1])
	}
	return out
}

// A feed's address may carry a secret, so a guest of a shared subscription reads its events but never the
// address, over DAV or on a page; the owner's page still names it.
func TestASharedSubscriptionKeepsItsFeedFromTheGuest(t *testing.T) {
	f := startFeed(t)
	a, owner := subscriber(t, f.Server)
	path := subscribe(t, owner, f.URL+"/f.ics")
	if resp := owner.Post(t, "calendar.collection.share", url.Values{"to": {User2}, "access": {"read"}}, path); resp.StatusCode != http.StatusFound {
		t.Fatalf("sharing answered %s", resp.Status)
	}
	guest := a.SignIn(t, User2)
	home := CalendarsOf(User2)
	guestPath := Here + home + strings.TrimSuffix(strings.TrimPrefix(path, Here+CalendarsOf(User)), "/") + "~" + User + "/"
	if resp := guest.Post(t, "calendar.collection.accept", url.Values{}, guestPath); resp.StatusCode != http.StatusFound {
		t.Fatalf("accepting answered %s", resp.Status)
	}

	req, err := http.NewRequest("PROPFIND", a.URL+home, strings.NewReader(
		`<D:propfind xmlns:D="DAV:" xmlns:CS="http://calendarserver.org/ns/"><D:prop>`+
			`<D:resourcetype/><D:displayname/><CS:source/></D:prop></D:propfind>`))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(User2, Password)
	req.Header.Set("Depth", "1")
	req.Header.Set("Content-Type", "application/xml")
	resp := a.Client().Do(t, req)
	if resp.StatusCode != http.StatusMultiStatus || !strings.Contains(resp.Text, strings.TrimPrefix(guestPath, Here)) || !strings.Contains(resp.Text, "Hols") {
		t.Fatalf("the guest's PROPFIND answered %s without the shared subscription:\n%s", resp.Status, resp.Text)
	}
	if strings.Contains(resp.Text, f.URL) {
		t.Errorf("the guest's PROPFIND names the feed:\n%s", resp.Text)
	}
	if page := guest.Page(t, "calendar.collection", guestPath); !strings.Contains(page, "Hols") || strings.Contains(page, f.URL) {
		t.Error("the guest's page of the subscription names the feed, or is not the subscription")
	}
	if page := owner.Page(t, "calendar.collection", path); !strings.Contains(page, f.URL+"/f.ics") {
		t.Error("the owner's page does not name the feed")
	}
}

// Refreshing replaces what the feed dropped, keeps the copy while it is down, and unsubscribing takes both
// the calendar and the account's entry, so the feed can be followed afresh.
func TestASubscriptionFollowsItsFeed(t *testing.T) {
	f := startFeed(t)
	a, c := subscriber(t, f.Server)
	path := subscribe(t, c, f.URL+"/f.ics")

	c.Post(t, "calendar.refresh", url.Values{})
	if f.hits.Load() != 2 || f.notModified.Load() != 1 {
		t.Fatalf("after one refresh the feed saw %d requests, %d answered not modified; want 2 and 1",
			f.hits.Load(), f.notModified.Load())
	}
	f.summary.Store("Fair")
	c.Post(t, "calendar.refresh", url.Values{})
	if month := c.Page(t, "calendar.month"); !strings.Contains(month, "Fair") || strings.Contains(month, "Feast") {
		t.Fatal("the refresh did not replace Feast with Fair")
	}
	f.down.Store(true)
	c.Post(t, "calendar.refresh", url.Values{})
	if f.hits.Load() != 4 || !strings.Contains(c.Page(t, "calendar.month"), "Fair") {
		t.Fatalf("a failed refresh (request %d) dropped the copy kept", f.hits.Load())
	}

	if resp := c.Post(t, "calendar.collection.delete", url.Values{}, path); resp.StatusCode != http.StatusFound {
		t.Fatalf("unsubscribing answered %s", resp.Status)
	}
	if c.Listed(t)[path] {
		t.Fatal("the calendar is still listed after unsubscribing")
	}
	if resp := a.DAV(t, "PROPFIND", strings.TrimPrefix(path, Here), map[string]string{"Depth": "0"}, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the calendar still answers over DAV: %s", resp.Status)
	}
	f.down.Store(false)
	if again := subscribe(t, c, f.URL+"/f.ics"); again != path {
		t.Errorf("following the feed again made %s, want %s", again, path)
	}
}

// A phone deleting the calendar is the reader unsubscribing: the next page does not make it again.
func TestAPhoneDeletingASubscriptionUnsubscribes(t *testing.T) {
	f := startFeed(t)
	a, c := subscriber(t, f.Server)
	path := subscribe(t, c, f.URL+"/f.ics")
	if resp := a.DAV(t, http.MethodDelete, strings.TrimPrefix(path, Here), nil, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("the phone's DELETE answered %s", resp.Status)
	}
	if c.Listed(t)[path] {
		t.Fatal("the page made the deleted calendar again")
	}
	if again := subscribe(t, c, f.URL+"/f.ics"); again != path {
		t.Errorf("following the feed again made %s, want %s", again, path)
	}
}

// followers are two alborz reading one mail server with METADATA, so an account's subscriptions are
// one list both keep, and the first following the feed.
func followers(t *testing.T, f *feed) (first, second *Client, path string) {
	t.Helper()
	srv := IMAP(t, Metadata())
	a, b := Alborz(t, WithIMAP(srv), Guarded(f.Client().Transport)), Alborz(t, WithIMAP(srv), Guarded(f.Client().Transport))
	first, second = a.SignIn(t, User), b.SignIn(t, User)
	path = subscribe(t, first, f.URL+"/f.ics")
	if !second.Listed(t)[path] || !strings.Contains(second.Page(t, "calendar.month"), "Feast") {
		t.Fatalf("the other alborz does not list %s with the feed's event", path)
	}
	return first, second, path
}

func TestAnotherAlborzFollowsTheSameList(t *testing.T) {
	followers(t, startFeed(t))
}

func TestARenameTravels(t *testing.T) {
	first, second, path := followers(t, startFeed(t))
	resp := first.Post(t, "calendar.collection", url.Values{"name": {"Feasts"}, "color": {"#654321"}}, path)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("renaming answered %s", resp.Status)
	}
	// The list learns of the change on the next page, the one the redirect names.
	first.Follow(t, resp.Header.Get("Location"))
	if page := second.Page(t, "calendar.collection", path); !strings.Contains(page, "Feasts") || !strings.Contains(page, "#654321") {
		t.Error("the other alborz does not call the calendar Feasts in #654321")
	}
}

func TestAnUnsubscribeTravels(t *testing.T) {
	first, second, path := followers(t, startFeed(t))
	resp := first.Post(t, "calendar.collection.delete", url.Values{}, path)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("unsubscribing answered %s", resp.Status)
	}
	first.Follow(t, resp.Header.Get("Location"))
	if second.Listed(t)[path] {
		t.Error("the other alborz still lists the calendar after unsubscribing")
	}
}
