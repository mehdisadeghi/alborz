package dates

import (
	"fmt"
	"strings"
	"time"

	"git.mehdix.org/alborz/internal/calsys"
	"git.mehdix.org/alborz/internal/locale"
)

// Gregorian fields are picked, since a native date picker speaks only Gregorian; other calendars take dates typed.
const (
	isoDate     = "2006-01-02"
	isoDateTime = "2006-01-02T15:04"
	typedDate   = "%04d/%02d/%02d"
	typedTime   = "%02d:%02d"
)

// Field is a date field's text and the calendar it is written in, so it is read back in that calendar and
// never by its shape.
type Field struct {
	Value, Calendar string
	// Other is the calendar of a second input beside the field, for a reader counting in two calendars or
	// a date written in one that is not the reader's. The input is never filled: a day typed into it is the
	// field's, in its calendar.
	Other string
}

// Typed reports whether the field takes its date typed rather than picked.
func (f Field) Typed() bool { return f.Calendar != calsys.Gregorian }

// Empty reports whether the field holds no date.
func (f Field) Empty() bool { return f.Value == "" }

// Input and InputTime write t in the primary calendar, or in Gregorian where the primary cannot count it; zero is an empty field.
func (r Reader) Input(t time.Time) Field {
	return r.inputIn(r.calendarFor(t), t, false)
}

func (r Reader) InputTime(t time.Time) Field {
	return r.inputIn(r.calendarFor(t), t, true)
}

// InputIn is Input for a date a card counts in the calendar named, so a day written in that calendar is
// asked for as it was written.
func (r Reader) InputIn(t time.Time, written string) Field {
	cal := r.writtenIn(written)
	if !t.IsZero() {
		cal = calsys.For(cal, t)
	}
	return r.inputIn(cal, t, false)
}

func (r Reader) calendarFor(t time.Time) calsys.System {
	if t.IsZero() {
		return r.Calendar()
	}
	return calsys.For(r.Calendar(), t)
}

// writtenIn is the calendar a stored date is written in, the reader's own where none is named.
func (r Reader) writtenIn(written string) calsys.System {
	if calsys.Known(written) == "" {
		return r.Calendar()
	}
	return calsys.Of(written)
}

func (r Reader) inputIn(cal calsys.System, t time.Time, clock bool) Field {
	f := Field{Calendar: cal.Name(), Other: r.other(cal)}
	switch {
	case t.IsZero():
	case !f.Typed() && clock:
		f.Value = t.Format(isoDateTime)
	case !f.Typed():
		f.Value = t.Format(isoDate)
	default:
		y, m, d := cal.Date(t)
		f.Value = locale.Shape(r.Lang, fmt.Sprintf(typedDate, y, m, d))
		if clock {
			f.Value += " " + locale.Shape(r.Lang, fmt.Sprintf(typedTime, t.Hour(), t.Minute()))
		}
	}
	return f
}

// other is the calendar of the second input a reader counting in two calendars is offered: the one the
// date is not written in, empty where the reader counts in one calendar.
func (r Reader) other(cal calsys.System) string {
	named := []string{r.Calendar().Name()}
	if r.Secondary != "" {
		named = append(named, calsys.Of(r.Secondary).Name())
	}
	for _, name := range named {
		if name != cal.Name() {
			return name
		}
	}
	return ""
}

// Example and ExampleTime show today as a typed field in f's calendar expects it.
func (r Reader) Example(f Field) string {
	return r.inputIn(calsys.Of(f.Calendar), r.In(time.Now()), false).Value
}

func (r Reader) ExampleTime(f Field) string {
	return r.inputIn(calsys.Of(f.Calendar), r.In(time.Now()), true).Value
}

// Day is Input for an ISO day string; anything else is kept as written, in the primary calendar.
func (r Reader) Day(iso string) Field { return r.DayIn(iso, "") }

// DayIn is Day for a date a card counts in the calendar named.
func (r Reader) DayIn(iso, written string) Field {
	cal := r.writtenIn(written)
	if t, err := time.Parse(isoDate, iso); err == nil {
		return r.InputIn(t, cal.Name())
	}
	return Field{Value: iso, Calendar: cal.Name(), Other: r.other(cal)}
}

// Read and ReadTime read the field in the calendar it names.
func (f Field) Read(loc *time.Location) (time.Time, error)     { return f.read(loc, false) }
func (f Field) ReadTime(loc *time.Location) (time.Time, error) { return f.read(loc, true) }

func (f Field) read(loc *time.Location, clock bool) (time.Time, error) {
	cal, err := f.calendar()
	if err != nil {
		return time.Time{}, err
	}
	if !f.Typed() {
		layout := isoDate
		if clock {
			layout = isoDateTime
		}
		return time.ParseInLocation(layout, f.Value, loc)
	}
	day, rest, err := typedDay(cal, f.Value, loc)
	if err != nil || !clock && rest != "" || clock && rest == "" {
		message := "not a date"
		if clock {
			message = "not a date and time"
		}
		return time.Time{}, fmt.Errorf(message+": %q", f.Value)
	}
	if !clock {
		return day, nil
	}
	var h, m int
	if _, err := fmt.Sscanf(rest, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return time.Time{}, fmt.Errorf("not a time: %q", rest)
	}
	return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute), nil
}

func (f Field) calendar() (calsys.System, error) {
	if calsys.Known(f.Calendar) == "" {
		return calsys.System{}, fmt.Errorf("no calendar %q", f.Calendar)
	}
	return calsys.Of(f.Calendar), nil
}

func typedDay(cal calsys.System, s string, loc *time.Location) (time.Time, string, error) {
	s = strings.TrimSpace(locale.Latin(s))
	date, rest, _ := strings.Cut(s, " ")
	var y, m, d int
	if n, err := fmt.Sscanf(strings.ReplaceAll(date, "-", "/"), "%d/%d/%d", &y, &m, &d); n != 3 || err != nil {
		return time.Time{}, "", fmt.Errorf("not a date: %q", date)
	}
	t, err := cal.Day(y, m, d, loc)
	return t, strings.TrimSpace(rest), err
}
