package calendar

import (
	"fmt"
	"strings"
	"time"

	"git.mehdix.org/alborz/internal/calsys"
	"git.mehdix.org/alborz/pim/contacts"
	"git.mehdix.org/alborz/pim/dav"
	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav/caldav"
)

// datesRoot is where the calendars of contacts' dates stand among the collections, each under its account's name.
const datesRoot = "/alborz/contact-dates/"

// DatesCalendar is the calendar of an account's contacts' dates, named name: a calendar no server holds.
// Each account has one, listed with what is kept on this alborz after its calendars while its contacts
// name a date, shown unless hidden, and drawn from the cards when a page asks: a date is an all-day
// occurrence every Gregorian year, from the year the card names where it names one, and 29 February
// falls on 28 February in a common year. Nothing is written to it, and nothing of it is stored,
// exported or served to a DAV client.
func DatesCalendar(account, name string) dav.Collection {
	return dav.Collection{Path: datesRoot + dav.SafeObjectName(strings.ToLower(account)) + "/", Name: name,
		Account: account, Components: []string{ical.CompEvent}, Source: dav.SourceHere, Dates: true}
}

// IsDates says whether a collection's path is that of a calendar of contacts' dates.
func IsDates(path string) bool { return strings.HasPrefix(path, datesRoot) }

// DateOccurrences draws the contacts' dates that fall between start and end as occurrences of in.
// title names one from the contact's name, the date and the years since the year it names, zero for
// none.
func DateOccurrences(in dav.Collection, dated []contacts.Dated, title func(name string, date contacts.Date, years int) string, loc *time.Location, start, end time.Time) []Occurrence {
	var out []Occurrence
	for _, contact := range dated {
		for i, date := range contact.Dates {
			sys, scaled := calsys.FromRSCALE(date.Scale)
			for year := max(start.In(loc).Year(), date.Year); year <= end.In(loc).Year(); year++ {
				first := sys.Recurrence(year, int(date.Month), date.Day, loc)
				if first.IsZero() {
					continue
				}
				last := first.AddDate(0, 0, 1)
				if !first.Before(end) || !last.After(start) {
					continue
				}
				years := 0
				if date.Year > 0 {
					years = year - date.Year
					if scaled {
						// The years are counted in the calendar the card names, so a Jalali birthday
						// keeps its own age and not the Gregorian year it first landed in.
						y, _, _ := sys.Date(first)
						years = y - date.Year
					}
				}
				event := ical.NewEvent()
				event.Props.SetText(ical.PropUID, fmt.Sprintf("%s#%d", contact.Path, i))
				event.Props.SetText(ical.PropSummary, title(contact.Name, date, years))
				event.Props.SetDate(ical.PropDateTimeStart, first)
				event.Props.SetDate(ical.PropDateTimeEnd, last)
				out = append(out, Occurrence{
					CalendarObject: &caldav.CalendarObject{Path: in.Path + strings.TrimPrefix(contact.Path, "/"), Data: NewCalendar(event.Component)},
					Account:        in.Account, Calendar: in.Name, ReadOnly: true, Contact: contact.Path,
					Event: event, Start: first, End: last,
				})
			}
		}
	}
	return out
}
