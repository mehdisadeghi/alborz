package alborz_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	. "git.mehdix.org/alborz/internal/alborztest"
	"github.com/emersion/go-imap/v2"
	"golang.org/x/net/html"
)

// A toolbar's row-scoped controls ship dark when the list has no rows: a control that can only
// answer "Nothing selected." is not one to offer, and one that counts what it did to nothing
// sends the reader looking for a change that never happened.
//
// The rule is checked on every list page, whole, narrowed to nothing by a filter, search, or view,
// and with rows. A control is row-scoped when it names a form the rows' checkboxes belong to; the
// forms that are not row-scoped (the reload form) are marked by the absence of data-bulk.

// bulkForms is each form a page marks as the rows' own, and how many of its checkboxes the page has.
func bulkForms(t *testing.T, page string) map[string]int {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	marked := map[string]bool{}
	counts := map[string]int{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			m := map[string]string{}
			for _, a := range n.Attr {
				m[a.Key] = a.Val
			}
			if n.Data == "form" && has(n, "data-bulk") {
				marked[m["id"]] = true
			}
			if n.Data == "input" && m["type"] == "checkbox" && m["form"] != "" {
				counts[m["form"]]++
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	for id := range marked {
		if _, ok := counts[id]; !ok {
			counts[id] = 0
		}
	}
	return counts
}

func attrs(n *html.Node) map[string]string {
	m := map[string]string{}
	for _, a := range n.Attr {
		m[a.Key] = a.Val
	}
	return m
}

func has(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func text(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(sb.String()), " ")
}

func hasClass(m map[string]string, want string) bool {
	return slices.Contains(strings.Fields(m["class"]), want)
}

// rowActions is each control in the page's toolbar that names one of its bulk forms, as a reader
// without script can press it: its label, and whether the markup ships it dark.
func rowActions(t *testing.T, page string) []struct {
	label    string
	disabled bool
} {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	counts := bulkForms(t, page)
	var toolbar *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			m := attrs(n)
			if n.Data == "section" && hasClass(m, "actions") && m["data-tour"] == "toolbar" {
				toolbar = n
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if toolbar == nil {
		return nil
	}
	var out []struct {
		label    string
		disabled bool
	}
	var walk2 func(*html.Node)
	walk2 = func(n *html.Node) {
		if n.Type == html.ElementNode {
			m := attrs(n)
			// A control is row-scoped when it names a form the page marks as the rows' own.
			if (n.Data == "button" || n.Data == "select") && m["form"] != "" {
				rows, known := counts[m["form"]]
				if known && rows == 0 {
					label := m["title"]
					if label == "" {
						label = text(n)
					}
					out = append(out, struct {
						label    string
						disabled bool
					}{label, has(n, "disabled")})
				}
			}
			if n.Data == "button" || n.Data == "a" {
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk2(c)
		}
	}
	walk2(toolbar)
	return out
}

func TestARowActionShipsDarkWhenTheListHasNoRows(t *testing.T) {
	a := Alborz(t, WithDAVHere())
	c := a.SignIn(t, User)
	cal := c.CreateCalendar(t, "Plans", "")
	tasks := c.CreateCalendar(t, "Chores", "tasks")
	journalDir := c.CreateCalendar(t, "Log", "journal")
	book := c.CreateBook(t, "People")
	today := time.Now().UTC().Format("20060102")
	a.Put(t, cal+"today.ics", "text/calendar", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//test//EN\r\nBEGIN:VEVENT\r\nUID:today\r\nDTSTAMP:"+today+"T080000Z\r\nDTSTART:"+today+"T100000Z\r\nDTEND:"+today+"T110000Z\r\nSUMMARY:Today's event\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	a.Put(t, tasks+"t.ics", "text/calendar", Todo("t1", "Task"))
	a.Put(t, journalDir+"j.ics", "text/calendar", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//test//EN\r\nBEGIN:VJOURNAL\r\nUID:j1\r\nDTSTAMP:20260901T080000Z\r\nSUMMARY:Entry\r\nEND:VJOURNAL\r\nEND:VCALENDAR\r\n")
	a.Put(t, book+"p.vcf", "text/vcard", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:p1\r\nFN:Person\r\nN:Person;;;\r\nEND:VCARD\r\n")
	emptyMailbox(t, a, c, "INBOX")

	// Every list page, with rows and with none: the same rule, that a row-scoped control is dark
	// when the page has no row to act on.
	for _, list := range []struct{ name, path string }{
		{"contacts", a.Path("contacts.list")},
		{"contacts narrowed", a.Path("contacts.list", url.Values{"book": {"zz"}})},
		{"calendar month", a.Path("calendar.month")},
		{"calendar month narrowed", a.Path("calendar.month", url.Values{"cal": {"zz"}})},
		{"calendar list", a.Path("calendar.month", url.Values{"view": {"list"}})},
		{"calendar list narrowed", a.Path("calendar.month", url.Values{"view": {"list"}, "cal": {"zz"}})},
		{"agenda banded by day", a.Path("calendar.month", url.Values{"view": {"list"}, "group": {"day"}})},
		{"agenda banded narrowed", a.Path("calendar.month", url.Values{"view": {"list"}, "group": {"day"}, "cal": {"zz"}})},
		{"calendar search no hits", a.Path("calendar.search", url.Values{"query": {"zz"}})},
		{"tasks", a.Path("calendar.tasks")},
		{"tasks narrowed", a.Path("calendar.tasks", url.Values{"cal": {"zz"}})},
		{"journal", a.Path("calendar.journal")},
		{"journal narrowed", a.Path("calendar.journal", url.Values{"cal": {"zz"}})},
		{"mail INBOX empty", a.Path("mail.mailbox", "INBOX")},
		{"mail INBOX", a.Path("mail.mailbox", "INBOX/Lists")},
		{"mail search no hits", a.Path("mail.mailbox", "INBOX/Lists", url.Values{"query": {"zz"}})},
		{"mail starred view", a.Path("mail.mailbox", "INBOX/Lists", url.Values{"view": {"starred"}})},
		{"mail merged view", a.Path("mail.mailbox", "Junk", url.Values{"all": {"1"}})},
		{"contacts trash", a.Path("contacts.trash")},
		{"calendar trash", a.Path("calendar.trash")},
	} {
		body := c.Follow(t, list.path)
		for _, act := range rowActions(t, body) {
			if !act.disabled {
				t.Errorf("%s (%s) offers %q with no row to act on", list.name, list.path, act.label)
			}
		}
	}
}

// emptyMailbox deletes every message in the folder and expunges them.
func emptyMailbox(t *testing.T, a *App, client *Client, mbox string) {
	t.Helper()
	c := a.IMAP.Dial(t)
	if _, err := c.Select(mbox, nil).Wait(); err != nil {
		t.Fatal(err)
	}
	uids := imap.UIDSet{{Start: 1, Stop: 1000000}}
	if _, err := c.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{uids}}, nil).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store(imap.UIDSet(uids), &imap.StoreFlags{
		Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted},
	}, nil).Collect(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Expunge().Collect(); err != nil {
		t.Fatal(err)
	}
	// The direct IMAP write bypasses alborz's cache events. Refresh explicitly
	// so the page under test cannot race the asynchronous watcher.
	if resp := client.Post(t, "mail.mailbox.refresh", nil, mbox); resp.StatusCode != http.StatusFound {
		t.Fatalf("refresh %s answered %s", mbox, resp.Status)
	}
}
