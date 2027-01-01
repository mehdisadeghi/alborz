package web_test

import (
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
	nethtml "golang.org/x/net/html"
)

func TestPinningMovesAnOldMessageToTheFirstPage(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	list := a.Path("mail.mailbox", "INBOX", url.Values{"account": {User}, "ipp": {"100"}})
	all := rowUIDs(c.Follow(t, list))
	if len(all) < 2 {
		t.Fatalf("the inbox holds %v, want at least two messages", all)
	}
	pinned := all[len(all)-1]
	_ = c.Page(t, "mail.message", "INBOX", pinned, url.Values{"account": {User}, "ipp": {"100"}, "from": {list}})
	resp := c.Post(t, "mail.messages.flag", url.Values{
		"uids": {pinned}, "flags": {"$Pinned"}, "action": {"add"},
	}, "INBOX")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("pinning answered %s", resp.Status)
	}
	first := rowUIDs(c.Page(t, "mail.mailbox", "INBOX", url.Values{"account": {User}, "ipp": {"1"}}))
	if len(first) != 1 || first[0] != pinned {
		t.Fatalf("the first page holds %v, want the pinned message %s", first, pinned)
	}
	page := c.Page(t, "mail.message", "INBOX", pinned, url.Values{"account": {User}, "ipp": {"100"}, "from": {list}})
	if got := neighbourUID(t, page, "k"); got != "" {
		t.Errorf("the first pinned message has a previous neighbour %q", got)
	}
	if got := neighbourUID(t, page, "j"); got != all[0] {
		t.Errorf("the pinned message steps to %q, want %q", got, all[0])
	}

	resp = c.Post(t, "mail.messages.flag", url.Values{
		"uids": {pinned}, "flags": {"$Pinned"}, "action": {"remove"},
	}, "INBOX")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("unpinning answered %s", resp.Status)
	}
	if got := rowUIDs(c.Page(t, "mail.mailbox", "INBOX", url.Values{"account": {User}, "ipp": {"100"}})); !slices.Equal(got, all) {
		t.Fatalf("unpinning left the order %v, want %v", got, all)
	}
}

type rowPin struct {
	action  string
	fields  url.Values
	uid     string
	pressed bool
	lit     bool
}

// rowPins reads the actual row forms, including their state and submission fields.
func rowPins(page string) []rowPin {
	doc, err := nethtml.Parse(strings.NewReader(page))
	if err != nil {
		return nil
	}
	var out []rowPin
	var walk func(*nethtml.Node)
	walk = func(n *nethtml.Node) {
		if n.Type == nethtml.ElementNode && n.Data == "form" {
			class := ""
			for _, attr := range n.Attr {
				if attr.Key == "class" {
					class = attr.Val
				}
			}
			if slices.Contains(strings.Fields(class), "row-pin") {
				p := rowPin{fields: url.Values{}}
				for _, attr := range n.Attr {
					if attr.Key == "action" {
						p.action = html.UnescapeString(attr.Val)
					}
				}
				for child := n.FirstChild; child != nil; child = child.NextSibling {
					if child.Type != nethtml.ElementNode {
						continue
					}
					var name, value string
					for _, attr := range child.Attr {
						switch attr.Key {
						case "name":
							name = attr.Val
						case "value":
							value = attr.Val
						case "aria-pressed":
							p.pressed = attr.Val == "true"
						case "class":
							p.lit = p.lit || slices.Contains(strings.Fields(attr.Val), "is-pinned")
						}
					}
					if child.Data == "input" && name != "" {
						p.fields.Set(name, value)
						if name == "uids" {
							p.uid = value
						}
					}
				}
				out = append(out, p)
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	return out
}

func TestRowPinButtonPinsAndUnpins(t *testing.T) {
	t.Parallel()
	_, c := SignedIn(t, User)
	page := c.Page(t, "mail.mailbox", "INBOX", url.Values{"ipp": {"100"}})
	all := rowUIDs(page)
	controls := rowPins(page)
	if len(controls) != len(all) || len(all) < 2 {
		t.Fatalf("the list has %d rows and %d pin controls", len(all), len(controls))
	}
	var chosen rowPin
	for _, control := range controls {
		if control.uid == all[len(all)-1] {
			chosen = control
		}
	}
	if chosen.action == "" || chosen.pressed || chosen.lit {
		t.Fatalf("the oldest row's pin control is not an unpinned button: %+v", chosen)
	}
	resp := c.PostTo(t, chosen.action, chosen.fields)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the row pin button answered %s", resp.Status)
	}

	first := c.Page(t, "mail.mailbox", "INBOX", url.Values{"ipp": {"1"}})
	firstControls := rowPins(first)
	if len(firstControls) != 1 || firstControls[0].uid != chosen.uid || !firstControls[0].pressed || !firstControls[0].lit {
		t.Fatalf("the pinned row does not show a lit pressed pin: %+v", firstControls)
	}
	resp = c.PostTo(t, firstControls[0].action, firstControls[0].fields)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the row unpin button answered %s", resp.Status)
	}
	if got := rowUIDs(c.Page(t, "mail.mailbox", "INBOX", url.Values{"ipp": {"100"}})); !slices.Equal(got, all) {
		t.Fatalf("the row unpin button left the order %v, want %v", got, all)
	}
}

func TestPinningKeepsSortedNavigationInListOrder(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	list := a.Path("mail.mailbox", "INBOX", url.Values{"account": {User}, "sort": {"subject"}, "dir": {"asc"}, "ipp": {"100"}})
	ordered := rowUIDs(c.Follow(t, list))
	if len(ordered) < 3 {
		t.Fatalf("the sorted list has %d rows, want at least three", len(ordered))
	}
	pinned := ordered[len(ordered)-1]
	resp := c.Post(t, "mail.messages.flag", url.Values{
		"uids": {pinned}, "flags": {"$Pinned"}, "action": {"add"},
	}, "INBOX")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("pinning answered %s", resp.Status)
	}

	message := func(uid string) string {
		return c.Page(t, "mail.message", "INBOX", uid, url.Values{
			"account": {User}, "sort": {"subject"}, "dir": {"asc"}, "from": {list},
		})
	}
	page := message(pinned)
	if got := neighbourUID(t, page, "k"); got != "" {
		t.Errorf("the first pinned message has a previous neighbour %q", got)
	}
	if got := neighbourUID(t, page, "j"); got != ordered[0] {
		t.Errorf("the pinned message steps to %q, want %q", got, ordered[0])
	}

	page = message(ordered[0])
	if got := neighbourUID(t, page, "k"); got != pinned {
		t.Errorf("the second message steps back to %q, want the pin %q", got, pinned)
	}
	if got := neighbourUID(t, page, "j"); got != ordered[1] {
		t.Errorf("the second message steps to %q, want %q", got, ordered[1])
	}
}
