package calendar_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"git.mehdix.org/alborz/pim/calendar"
	"git.mehdix.org/alborz/pim/contacts"
)

func TestDateOccurrences(t *testing.T) {
	loc := time.FixedZone("east", 3*3600+1800)
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, loc) }
	in := calendar.DatesCalendar("A@Example.org", "Birthdays")
	title := func(name string, date contacts.Date, years int) string {
		return fmt.Sprintf("%s %s%s %d", name, date.Occasion, date.Label, years)
	}
	for _, tc := range []struct {
		name       string
		date       contacts.Date
		start, end time.Time
		want       []string
	}{
		{"the age is the years since the year named", contacts.Date{Occasion: contacts.Birth, Year: 1985, Month: time.April, Day: 12},
			day(2026, time.April, 1), day(2026, time.May, 1), []string{"2026-04-12 Parvin birth 41"}},
		{"no year, no age", contacts.Date{Occasion: contacts.Birth, Month: time.April, Day: 12},
			day(2026, time.April, 1), day(2026, time.May, 1), []string{"2026-04-12 Parvin birth 0"}},
		{"a span over the new year holds each year's", contacts.Date{Occasion: contacts.Anniversary, Year: 2009, Month: time.January, Day: 3},
			day(2025, time.December, 25), day(2027, time.January, 8), []string{"2026-01-03 Parvin anniversary 17", "2027-01-03 Parvin anniversary 18"}},
		{"December seen from January's page", contacts.Date{Label: "Moved", Year: 2020, Month: time.December, Day: 30},
			day(2025, time.December, 25), day(2026, time.February, 8), []string{"2025-12-30 Parvin Moved 5"}},
		{"the leap day in a leap year", contacts.Date{Occasion: contacts.Birth, Year: 1996, Month: time.February, Day: 29},
			day(2028, time.February, 1), day(2028, time.March, 1), []string{"2028-02-29 Parvin birth 32"}},
		{"the leap day in a common year", contacts.Date{Occasion: contacts.Birth, Year: 1996, Month: time.February, Day: 29},
			day(2026, time.February, 1), day(2026, time.March, 8), []string{"2026-02-28 Parvin birth 30"}},
		{"a Solar Hijri day keeps its own year", contacts.Date{Occasion: contacts.Birth, Year: 1368, Month: time.January, Day: 1, Scale: "PERSIAN"},
			day(2024, time.March, 1), day(2026, time.March, 25), []string{"2024-03-20 Parvin birth 35", "2025-03-21 Parvin birth 36", "2026-03-21 Parvin birth 37"}},
		{"a Solar Hijri leap day falls on the last day the year has", contacts.Date{Occasion: contacts.Birth, Year: 1375, Month: time.December, Day: 30, Scale: "PERSIAN"},
			day(2026, time.March, 1), day(2026, time.March, 25), []string{"2026-03-20 Parvin birth 29"}},
		{"the day itself has no age", contacts.Date{Occasion: contacts.Birth, Year: 2026, Month: time.April, Day: 12},
			day(2026, time.April, 1), day(2026, time.May, 1), []string{"2026-04-12 Parvin birth 0"}},
		{"none before the year named", contacts.Date{Occasion: contacts.Birth, Year: 2027, Month: time.April, Day: 12},
			day(2026, time.April, 1), day(2026, time.May, 1), nil},
		{"the end is not in the span", contacts.Date{Occasion: contacts.Birth, Month: time.May, Day: 1},
			day(2026, time.April, 1), day(2026, time.May, 1), nil},
		{"a day is in the span it begins", contacts.Date{Occasion: contacts.Birth, Month: time.April, Day: 12},
			day(2026, time.April, 12), day(2026, time.April, 13), []string{"2026-04-12 Parvin birth 0"}},
	} {
		dated := []contacts.Dated{{Path: "/dav/books/a/parvin.vcf", Name: "Parvin", Dates: []contacts.Date{tc.date}}}
		var got []string
		for _, oc := range calendar.DateOccurrences(in, dated, title, loc, tc.start, tc.end) {
			got = append(got, oc.Start.Format(time.DateOnly)+" "+oc.Summary())
			if !oc.AllDay() || !oc.ReadOnly || oc.Recurs() || oc.Contact != "/dav/books/a/parvin.vcf" || oc.Account != "A@Example.org" ||
				!calendar.IsDates(oc.Path) || !oc.End.Equal(oc.Start.AddDate(0, 0, 1)) || oc.Start.Location() != loc {
				t.Errorf("%s: the occurrence is %+v, want a read-only day of the contact's in the reader's zone", tc.name, oc)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: drawn %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Two dates of one card on one day are two rows.
func TestDateOccurrencesAreToldApart(t *testing.T) {
	loc := time.UTC
	dated := []contacts.Dated{{Path: "/b/p.vcf", Name: "Parvin", Dates: []contacts.Date{
		{Occasion: contacts.Birth, Month: time.April, Day: 12}, {Occasion: contacts.Anniversary, Month: time.April, Day: 12}}}}
	got := calendar.DateOccurrences(calendar.DatesCalendar("a@example.org", "Birthdays"), dated,
		func(string, contacts.Date, int) string { return "" }, loc, time.Date(2026, 4, 1, 0, 0, 0, 0, loc), time.Date(2026, 5, 1, 0, 0, 0, 0, loc))
	if len(got) != 2 || got[0].UID() == got[1].UID() {
		t.Errorf("two dates on one day are drawn as %d occurrences sharing a UID", len(got))
	}
}
