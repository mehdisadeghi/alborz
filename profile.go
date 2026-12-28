package alborz

import (
	"cmp"
	"strings"
	"time"
)

// Profile is the person's own choices, kept on every account signed in (ADR 52).
type Profile struct {
	Reading  Reading
	Writing  Writing
	Display  Display
	Gestures Gestures
	// Toured is set once a sign-in has opened the tour; it opens by itself only once.
	Toured bool
	// Place is where the reader said they are; an empty Name is none (ADR 79).
	Place Place
	// Clocks are the IANA zones the reader keeps a clock for, in the order chosen.
	Clocks []string
}

// Place is a point on Earth under the name the reader chose it by.
type Place struct {
	Name     string
	Lat, Lon float64
}

type Reading struct {
	// StartPage is the section opened at the root URL; empty keeps mail.
	StartPage       string
	MessagesPerPage int
	Timezone        string
	// FirstDayOfWeek counts as ISO 8601 does, 1 for Monday to 7 for Sunday; 0 was never chosen.
	FirstDayOfWeek int
	PreferHTML     bool
	// Primary and Secondary are calendar systems; empty means Gregorian and none.
	Primary   string
	Secondary string
	// NoWeekNumbers is negative so existing profiles keep the month's week numbers.
	NoWeekNumbers bool
}

type Writing struct {
	// DefaultAccount writes a new message opened under no account, while signed in; empty is none.
	DefaultAccount string
	PoolSignatures bool
	// NoAttribution is negative so existing profiles include the application footer.
	NoAttribution   bool
	ReplyBelowQuote bool
	// NoDirectionPart is negative so the zero value keeps the part.
	NoDirectionPart bool
}

// Display is empty where it follows the default.
type Display struct {
	Theme         string
	TextSize      string
	AlignByScript bool
	// HideAccountNames is negative so existing profiles keep their account labels.
	HideAccountNames bool
	Language         string
	// Status names the status bar's segments turned on; the bar keeps the order they were mounted in.
	Status []string
	// Addons names the add-ons turned on.
	Addons []string
	// PhoneBar puts the sections and the primary action at the bottom of a phone screen.
	PhoneBar bool
	// Accent is the reader's chosen accent colour as #rrggbb; empty uses the theme's.
	Accent string
}

const ProfileKey = "profile"

// DefaultMessagesPerPage is the page size of a reader who never chose one.
const DefaultMessagesPerPage = 50

// Page is one page of a list: its number, counted from zero, and how many rows a page holds.
type Page struct {
	Number, Size int
}

// Within is the page in a list of total rows. A page past the end is the
// last one: the list may have shrunk since the link was drawn.
func (p Page) Within(total int) Page {
	p.Number = min(p.Number, max(0, (total-1)/max(1, p.Size)))
	return p
}

// Rows are the bounds of the page's rows in a list of total rows.
func (p Page) Rows(total int) (from, to int) {
	from = min(p.Number*p.Size, total)
	return from, min(from+p.Size, total)
}

// Window is how many rows lie from the top of the list to the end of this page.
func (p Page) Window() int {
	return (p.Number + 1) * p.Size
}

// DefaultFirstDayOfWeek is Monday, the first day of an ISO 8601 week.
const DefaultFirstDayOfWeek = 1

// WeekStart is the weekday a week begins on.
func (r Reading) WeekStart() time.Weekday {
	return time.Weekday(cmp.Or(r.FirstDayOfWeek, DefaultFirstDayOfWeek) % 7)
}

// NormalizeAccent accepts a 3- or 6-digit hex colour and returns it as #rrggbb;
// anything else, including empty, returns "".
func NormalizeAccent(v string) string {
	v = strings.TrimSpace(v)
	if len(v) == 4 && v[0] == '#' {
		v = string([]byte{'#', v[1], v[1], v[2], v[2], v[3], v[3]})
	}
	if len(v) != 7 || v[0] != '#' {
		return ""
	}
	for i := 1; i < 7; i++ {
		c := v[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
			continue
		}
		return ""
	}
	return strings.ToLower(v)
}
