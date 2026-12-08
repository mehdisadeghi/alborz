package dates_test

import (
	"testing"
	"time"

	"git.mehdix.org/alborz/internal/dates"
)

// A date a card counts in a calendar of its own is asked for in that calendar, with the reader's other one
// offered empty beside it, so a form shows the day the card holds and takes either calendar's.
func TestADateFieldIsWrittenInItsOwnCalendar(t *testing.T) {
	day := time.Date(1989, time.March, 21, 0, 0, 0, 0, time.UTC)
	both := dates.Reader{Lang: "en", Primary: "gregorian", Secondary: "shcal"}
	field := both.InputIn(day, "shcal")
	if field.Value != "1368/01/01" || field.Calendar != "shcal" || field.Other != "gregorian" || !field.Typed() {
		t.Errorf("a Solar Hijri card is asked for as %+v, want 1368/01/01 in shcal with gregorian beside it", field)
	}
	if got, err := field.Read(time.UTC); err != nil || !got.Equal(day) {
		t.Errorf("the field reads back as %s, %v, want %s", got, err, day)
	}
	// The other input is a calendar, never a day: the form asks for one date twice, not for two dates.
	if field.Other != "" && field.Calendar == field.Other {
		t.Errorf("the field offers the calendar it is written in as its second input")
	}
	if got := both.Input(day); got.Value != "1989-03-21" || got.Calendar != "gregorian" || got.Other != "shcal" {
		t.Errorf("a day with no calendar of its own is asked for as %+v, want the reader's calendar and the other beside it", got)
	}
	if got := both.DayIn("1989-03-21", "shcal"); got.Value != "1368/01/01" || got.Calendar != "shcal" {
		t.Errorf("a card's day is asked for as %+v, want it in the card's calendar", got)
	}
}

// A reader counting in one calendar is offered one input.
func TestOneCalendarOneInput(t *testing.T) {
	r := dates.Reader{Lang: "en", Primary: "shcal"}
	field := r.Input(time.Date(1989, time.March, 21, 0, 0, 0, 0, time.UTC))
	if field.Other != "" {
		t.Errorf("a reader counting in one calendar is offered a second input in %q", field.Other)
	}
	// A calendar that cannot count the day is not asked for it; the day is written in one that can.
	far := r.Input(time.Date(4000, time.January, 1, 0, 0, 0, 0, time.UTC))
	if far.Calendar != "gregorian" || far.Value != "4000-01-01" {
		t.Errorf("a day past the Solar Hijri reckoning is asked for as %+v, want it in Gregorian", far)
	}
}
