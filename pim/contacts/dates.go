package contacts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/calsys"
	"git.mehdix.org/alborz/pim"
	"git.mehdix.org/alborz/pim/dav"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav/carddav"
)

// The occasions a card's own properties name; a labelled date has none.
const (
	Birth       = "birth"
	Anniversary = "anniversary"
	Death       = "death"
)

// Date is one date of a card: a day of the year it is counted in, each year.
type Date struct {
	// Occasion is Birth, Anniversary or Death; empty for a date another client labelled.
	Occasion string
	// Label is that label, empty where the client gave none.
	Label string
	// Year is zero where the card leaves it out.
	Year  int
	Month time.Month
	Day   int
	// Scale is the calendar the card counts the date in, empty for Gregorian. A date counted in a
	// calendar of its own comes round on the day that calendar gives it, not on the Gregorian day it
	// first landed on.
	Scale string
}

// LandsOn is the Gregorian day the date lands on, zero where the calendar cannot count it.
func (d Date) LandsOn() time.Time {
	if d.Year == 0 {
		return time.Time{}
	}
	sys, known := calsys.FromRSCALE(d.Scale)
	if !known {
		return time.Time{}
	}
	return sys.Time(d.Year, int(d.Month), d.Day, time.UTC)
}

const (
	fieldDeath       = "DEATHDATE"
	fieldAnniversary = "X-ANNIVERSARY"
	fieldDate        = "X-ABDATE"
	fieldLabel       = "X-ABLABEL"
	paramOmitYear    = "X-APPLE-OMIT-YEAR"
	paramScale       = "CALSCALE"
)

// datedFields are the properties that hold a date, each with its occasion.
var datedFields = []struct{ field, occasion string }{
	{vcard.FieldBirthday, Birth},
	{vcard.FieldAnniversary, Anniversary},
	{fieldAnniversary, Anniversary},
	{fieldDeath, Death},
	{fieldDate, ""},
}

// Dates are the dates the card names, each once, read as the clients that write them do:
//
//	BDAY, ANNIVERSARY   RFC 6350 6.2.5 and 6.2.6
//	DEATHDATE           RFC 6474 2.3, as Nextcloud writes it
//	X-ANNIVERSARY       the anniversary of a vCard 3.0, which has no ANNIVERSARY
//	itemN.X-ABDATE      Apple's dated line, also Google's and DAVx5's in a vCard 3.0, named by the
//	                    X-ABLabel of its group: _$!<Anniversary>!$_ is the anniversary, _$!<Other>!$_
//	                    names nothing, any other text is the reader's own label
//
// A value is a date-and-or-time (RFC 6350 4.3.4) of which the date counts, as written and in no zone:
// 19850412, or 1985-04-12 as a vCard 3.0 writes it, and --0412 or --04-12 where the year is left out.
// Apple leaves a year out by writing the date in the year its X-APPLE-OMIT-YEAR names.
// What names no month and day (1985, 1985-04, ---12, a time alone, VALUE=text), and a date counted in
// a CALSCALE alborz does not count, is no date here.
func Dates(card vcard.Card) []Date {
	var out []Date
	for _, kind := range datedFields {
		for _, field := range card[kind.field] {
			d, ok := readDate(field)
			if !ok {
				continue
			}
			d.Occasion = kind.occasion
			if kind.field == fieldDate {
				d.Occasion, d.Label = labelled(card, field.Group)
			}
			if !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	}
	return out
}

// labelled reads the X-ABLabel of a group as an occasion or a label of the reader's.
func labelled(card vcard.Card, group string) (occasion, label string) {
	for _, field := range card[fieldLabel] {
		if group == "" || !strings.EqualFold(field.Group, group) {
			continue
		}
		label = strings.TrimSpace(field.Value)
		if own, ok := strings.CutPrefix(label, "_$!<"); ok {
			if strings.EqualFold(strings.TrimSuffix(own, ">!$_"), Anniversary) {
				return Anniversary, ""
			}
			return "", ""
		}
		return "", label
	}
	return "", ""
}

func readDate(field *vcard.Field) (Date, bool) {
	if strings.EqualFold(field.Params.Get(vcard.ParamValue), "text") {
		return Date{}, false
	}
	scale := field.Params.Get(paramScale)
	sys, known := calsys.FromRSCALE(scale)
	if !known {
		return Date{}, false
	}
	scaled := scale != ""
	day, _, _ := strings.Cut(strings.TrimSpace(field.Value), "T")
	rest, yearless := strings.CutPrefix(day, "--")
	digits, want := strings.ReplaceAll(rest, "-", ""), 8
	if yearless {
		want = 4
	}
	if len(digits) != want || strings.Trim(digits, "0123456789") != "" {
		return Date{}, false
	}
	num := func(s string) int {
		n := 0
		for _, c := range s {
			n = n*10 + int(c-'0')
		}
		return n
	}
	var d Date
	// A date without a year may be the leap day, so it is checked in a year that has one.
	in := 2000
	if scaled {
		in = leapYear(sys, 1375)
	}
	if !yearless {
		d.Year, digits = num(digits[:4]), digits[4:]
		in = d.Year
	}
	d.Month, d.Day = time.Month(num(digits[:2])), num(digits[2:])
	if d.Month < 1 || d.Month > 12 || d.Day < 1 || d.Day > sys.DaysIn(in, int(d.Month)) {
		return Date{}, false
	}
	if scaled {
		d.Scale = sys.RSCALE()
	}
	if _, omitted := field.Params[paramOmitYear]; omitted {
		d.Year = 0
	}
	return d, true
}

// leapYear is a year the calendar has its leap day in, at or after near.
func leapYear(sys calsys.System, near int) int {
	for y := near; y < near+10; y++ {
		if sys.YearDays(y) > 365 {
			return y
		}
	}
	return near
}

// BirthdayDate is the card's birthday with the calendar it is counted in, and whether the card names a
// year for it. A day the card cannot count is no birthday here.
func BirthdayDate(card vcard.Card) (Date, bool) {
	for _, field := range card[vcard.FieldBirthday] {
		if d, ok := readDate(field); ok && d.Year != 0 {
			return d, true
		}
	}
	return Date{}, false
}

// BirthdayCalendar is the calendar the card counts its birthday in, Gregorian where it names none, so a
// form asks for the day the card holds and writes it back in the same calendar.
func BirthdayCalendar(card vcard.Card) string {
	d, _ := BirthdayDate(card)
	sys, _ := calsys.FromRSCALE(d.Scale)
	return sys.Name()
}

// Dated is a contact whose card names a date.
type Dated struct {
	// Path is the card's, Name the contact's as its row shows it.
	Path, Name string
	Dates      []Date
}

// datesQuery asks for the cards that hold a dated property, and of each no more than names and dates it.
var datesQuery = func() carddav.AddressBookQuery {
	query := carddav.AddressBookQuery{DataRequest: carddav.AddressDataRequest{Props: []string{
		vcard.FieldFormattedName, vcard.FieldName, vcard.FieldNickname, vcard.FieldOrganization, vcard.FieldEmail,
		vcard.FieldTelephone, vcard.FieldKind, appleKindField, fieldLabel,
	}}}
	for _, kind := range datedFields {
		query.DataRequest.Props = append(query.DataRequest.Props, kind.field)
		query.PropFilters = append(query.PropFilters, carddav.PropFilter{Name: kind.field})
	}
	return query
}()

// datedBook is what one read of an address book found, and the stamp of the copy read.
type datedBook struct {
	stamp    string
	contacts []Dated
}

func datedKey(account, book string) string { return strings.ToLower(account) + "\x00" + book }

// Dates are the contacts that name a date in the address books the login shows, none where it has no
// book. The error names each book not read, which costs the others nothing.
func (p *Books) Dates(ctx context.Context, login *alborz.Login) ([]Dated, error) {
	c, books, err := p.Open(ctx, login)
	if err != nil && !errors.Is(err, ErrNoAddressBook) {
		return nil, err
	}
	// What is held of a book leaves with it from the account's list.
	p.keepDates(login.Username(), books)
	if err != nil {
		return nil, nil
	}
	settings, err := pim.LoadSettings[Settings](ctx, login.Store(), settingsKey, "CardDAV")
	if err != nil {
		return nil, err
	}
	if settings.AddressBookFilter {
		books = slices.DeleteFunc(slices.Clone(books), func(book dav.Collection) bool {
			return !slices.ContainsFunc(settings.VisibleAddressBooks, func(path string) bool {
				return dav.CanonicalCollectionPath(path) == book.Path
			})
		})
	}
	var out []Dated
	var errs []error
	for _, result := range dav.Each(ctx, books, func(ctx context.Context, book dav.Collection) ([]Dated, error) {
		return p.datedIn(ctx, login, c, book.Path)
	}) {
		out = append(out, result.Value...)
		if result.Err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", result.Site.Name, result.Err))
		}
	}
	return out, errors.Join(errs...)
}

// heldDated returns the copy last read of a book, whatever stamp it was read under.
func (p *Books) heldDated(key string) ([]Dated, bool) {
	p.datedMu.Lock()
	defer p.datedMu.Unlock()
	held, ok := p.dated[key]
	if !ok {
		return nil, false
	}
	return held.contacts, true
}

// datedIn reads a book's dated contacts, again only once the copy of the book has changed (dav.Provider.Stamp);
// a book with no copy is asked each time. A failed re-query serves the copy held, stale dates
// being better than none on a page that must not wait on a slow server.
func (p *Books) datedIn(ctx context.Context, login *alborz.Login, c *carddav.Client, book string) ([]Dated, error) {
	key := datedKey(login.Username(), book)
	stamp, stamped := p.DAV.Stamp(ctx, login, book)
	p.datedMu.Lock()
	held, ok := p.dated[key]
	p.datedMu.Unlock()
	if stamped && ok && held.stamp == stamp {
		return held.contacts, nil
	}
	objects, err := c.QueryAddressBook(ctx, book, &datesQuery)
	if err != nil {
		if held, ok := p.heldDated(key); ok {
			return held, nil
		}
		return nil, err
	}
	var out []Dated
	for i := range objects {
		ao := AddressObject{AddressObject: &objects[i]}
		// A server that does not filter sends every card, the groups and the unread among them.
		if ao.Card == nil || ao.IsGroup() {
			continue
		}
		if dates := Dates(ao.Card); len(dates) > 0 {
			out = append(out, Dated{Path: ao.Path, Name: ao.DisplayName(), Dates: dates})
		}
	}
	if stamped {
		p.datedMu.Lock()
		p.dated[key] = datedBook{stamp, out}
		p.datedMu.Unlock()
	}
	return out, nil
}

// keepDates drops what is held of the account's books that are not among listed: none are once it signed out.
func (p *Books) keepDates(username string, listed []dav.Collection) {
	p.datedMu.Lock()
	defer p.datedMu.Unlock()
	for key := range p.dated {
		if book, own := strings.CutPrefix(key, datedKey(username, "")); own && dav.At(listed, book) == nil {
			delete(p.dated, key)
		}
	}
}
