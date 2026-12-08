package contacts_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"git.mehdix.org/alborz/pim/contacts"
	"github.com/emersion/go-vcard"
)

func TestDatesOfACard(t *testing.T) {
	const birth, wed = contacts.Birth, contacts.Anniversary
	for _, tc := range []struct {
		name, lines string
		want        []contacts.Date
	}{
		{"a date of vCard 4.0", "BDAY:19850412", []contacts.Date{{Occasion: birth, Year: 1985, Month: time.April, Day: 12}}},
		{"a date of vCard 3.0", "BDAY;VALUE=date:1985-04-12", []contacts.Date{{Occasion: birth, Year: 1985, Month: time.April, Day: 12}}},
		{"no year", "BDAY:--0412", []contacts.Date{{Occasion: birth, Month: time.April, Day: 12}}},
		{"no year, extended", "BDAY:--04-12", []contacts.Date{{Occasion: birth, Month: time.April, Day: 12}}},
		{"no year, on the leap day", "BDAY:--0229", []contacts.Date{{Occasion: birth, Month: time.February, Day: 29}}},
		{"Apple's omitted year", "BDAY;X-APPLE-OMIT-YEAR=1604:1604-04-12", []contacts.Date{{Occasion: birth, Month: time.April, Day: 12}}},
		{"a date-time", "BDAY:19850412T102200Z", []contacts.Date{{Occasion: birth, Year: 1985, Month: time.April, Day: 12}}},
		{"a date-time late in the day stays on its date", "BDAY:1953-10-15T23:10:00-05:00", []contacts.Date{{Occasion: birth, Year: 1953, Month: time.October, Day: 15}}},
		{"a date-time with no year", "BDAY:--0412T1022", []contacts.Date{{Occasion: birth, Month: time.April, Day: 12}}},
		{"an anniversary", "ANNIVERSARY:20090808T1430-0500", []contacts.Date{{Occasion: wed, Year: 2009, Month: time.August, Day: 8}}},
		{"an anniversary of vCard 3.0", "X-ANNIVERSARY:2009-08-08", []contacts.Date{{Occasion: wed, Year: 2009, Month: time.August, Day: 8}}},
		{"one anniversary written twice", "ANNIVERSARY:20090808\r\nX-ANNIVERSARY:2009-08-08", []contacts.Date{{Occasion: wed, Year: 2009, Month: time.August, Day: 8}}},
		{"a date of death", "DEATHDATE:19410405", []contacts.Date{{Occasion: contacts.Death, Year: 1941, Month: time.April, Day: 5}}},
		{"Apple's anniversary", "item1.X-ABDATE;type=pref:2009-08-08\r\nitem1.X-ABLabel:_$!<Anniversary>!$_", []contacts.Date{{Occasion: wed, Year: 2009, Month: time.August, Day: 8}}},
		{"Apple's other date", "item2.X-ABDATE:2015-01-31\r\nitem2.X-ABLabel:_$!<Other>!$_", []contacts.Date{{Year: 2015, Month: time.January, Day: 31}}},
		{"a labelled date", "item1.X-ABLabel:Graduation\r\nitem1.X-ABDATE:--0620", []contacts.Date{{Label: "Graduation", Month: time.June, Day: 20}}},
		{"two labelled dates keep their own labels", "item1.X-ABDATE:2001-06-20\r\nitem1.X-ABLabel:Graduation\r\nitem2.X-ABDATE:2011-03-01\r\nitem2.X-ABLabel:Moved",
			[]contacts.Date{{Label: "Graduation", Year: 2001, Month: time.June, Day: 20}, {Label: "Moved", Year: 2011, Month: time.March, Day: 1}}},
		{"a dated line with no label", "X-ABDATE:2015-01-31", []contacts.Date{{Year: 2015, Month: time.January, Day: 31}}},
		{"a year alone", "BDAY:1985", nil},
		{"a year and a month", "BDAY:1985-04", nil},
		{"a day alone", "BDAY:---12", nil},
		{"a time alone", "BDAY:T102200", nil},
		{"text", "BDAY;VALUE=text:circa 1800", nil},
		{"no such day", "BDAY:19850230", nil},
		{"29 February of a common year", "BDAY:19850229", nil},
		{"no such month", "BDAY:--1301", nil},
		{"a date in Solar Hijri", "BDAY;CALSCALE=persian:13640123", []contacts.Date{{Occasion: birth, Year: 1364, Month: time.January, Day: 23, Scale: "PERSIAN"}}},
		{"a Solar Hijri date with no year", "BDAY;CALSCALE=persian:--0123", []contacts.Date{{Occasion: birth, Month: time.January, Day: 23, Scale: "PERSIAN"}}},
		{"a Solar Hijri day its year lacks", "BDAY;CALSCALE=persian:13641230", nil},
		{"a scale alborz does not count", "BDAY;CALSCALE=hebrew:57450101", nil},
		{"no date", "", nil},
	} {
		card, err := vcard.NewDecoder(strings.NewReader("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Parvin\r\n" + tc.lines + "\r\nEND:VCARD\r\n")).Decode()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := contacts.Dates(card); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q reads as %+v, want %+v", tc.name, tc.lines, got, tc.want)
		}
	}
}
