# ADR 10: Solar Hijri recurrence and reckoning

Status: accepted, amended by ADR 73 (unreadable calendar data). Extends
ADR 9.

## Context

A Gregorian yearly rule anchored on 21 March drifts off 1 Farvardin in
the years the equinox moves. RFC 7529 lets a rule count months and
years in a named calendar (RSCALE) with SKIP for days a month lacks.
Few servers expand RSCALE.

## Decision

### Rules

1. The event form offers daily, weekly, monthly and yearly repeats,
   with an optional last day (UNTIL, in DTSTART's value type).
2. With Solar Hijri as the primary calendar, a monthly or yearly rule
   MUST be written with `RSCALE=PERSIAN;SKIP=BACKWARD`. Daily and weekly
   rules carry no RSCALE.
3. A rule the form cannot express (INTERVAL > 1, COUNT, any BYxxx, or a
   monthly or yearly rule in another scale) is shown as custom and kept
   unchanged.

### Expansion

4. Every rule is expanded by go-recur over the displayed window:
   RRULE with RSCALE and SKIP, RDATE, EXDATE, and overridden instances
   (RECURRENCE-ID, including RANGE=THISANDFUTURE). The go-ical fork
   reads a component and its overrides as one series; the go-webdav
   fork matches calendar-query time ranges on the same instances.
5. A series that cannot be expanded MUST show each component once, at
   its own DTSTART. A wrong instance is worse than a missing one.
6. alborz's own CalDAV store advertises CALDAV:supported-rscale-set
   with GREGORIAN and PERSIAN.

### Writes

7. Every PUT of `text/calendar` passes one check in the account's DAV
   transport. The RSCALE values of the new object, minus those of the
   object it replaces (a GET first, unless `If-None-Match: *`), MUST
   each be listed in the target calendar's supported-rscale-set.
   An empty set allows any scale. A calendar that sends no set, or is
   missing from the listing, allows none (RFC 7529 10).
8. A refused write fails with `ErrScaleUnlisted` and is shown as a form
   refusal or notice with one reason (`form.repeatscale`).

### Reckoning

9. Solar Hijri years are reckoned by Borkowski's algorithm (1996) in
   go-recur's `rscale` package, valid for years -61 to 3177. `calsys`
   holds only display concerns.
10. A date outside that range is shown in Gregorian, and its secondary
    Solar Hijri gloss is omitted.
11. Every date field carries the name of the calendar it is written in,
    in a hidden field: the primary calendar, or Gregorian for a stored
    date the primary cannot count. A field MUST be read in the calendar
    it names, never by the shape of its value.
12. Input outside the range is refused: a typed Solar Hijri date, and a
    month page whose neighbouring years are not reckoned.
13. A contact's date typed in Solar Hijri is written to its card with
    `CALSCALE=PERSIAN` and read back in that calendar. It is expanded on
    the day that calendar gives it each year, not on the Gregorian day it
    first landed on; a day the year lacks, 30 Esfand, falls on the last
    day of its month.
14. A form asks for a date in the calendar the stored one is written in,
    and names the reader's other calendar in a second input beside it, so
    the card keeps its calendar when a form is saved as shown and a day is
    typed in either. A day typed into the second input is the field's, in
    that input's calendar, and a form shown again asks for it there.

## Consequences

- A Solar Hijri monthly or yearly repeat is saved only to a calendar
  whose set lists PERSIAN or is empty.
- An event stored by another client with an RSCALE rule stays editable
  anywhere, since the edit adds no scale; copying it to a calendar
  without the set is refused.
- Replacing an object with an RSCALE rule costs one extra GET.
- A server that accepts an empty set but does not expand the rule
  shows the event once in its own views.
- A new calendar system needs a calendar in go-recur's `rscale` and a
  `calsys.System`.
- A card alborz writes with `CALSCALE=PERSIAN` is read by a client that
  ignores the scale as the Gregorian day its digits name, so a Solar
  Hijri birthday a phone shows is the day it was typed as, not the day
  it lands on.

## References

- RFC 5545 3.3.10, 3.8.5; RFC 7529 (RSCALE, SKIP, 10);
  RFC 4791 5.2.3, 9.9
- ADR 9
- `pim/contacts/dates.go` (`Date`, `BirthdayDate`, `BirthdayCalendar`,
  `readDate`, `leapYear`), `pim/contacts/carddav.go` (`Birthday`),
  `pim/contacts/web/contact.go` (`setBirthday`, `setScale`),
  `internal/dates/field.go` (`Field`, `Other`, `InputIn`, `DayIn`),
  `pim/calendar/dates.go` (`DateOccurrences`), `pim/calendar/recurrence.go`
  (`FormRepeat`, `SetRepeat`, `plain`), `pim/calendar/caldav.go`
  (`Occurrences`), `pim/dav/scales.go` (`scaleGuard`, `ErrScaleUnlisted`),
  `pim/store/caldav.go`, `internal/calsys/calsys.go` (`For`, `ParsePage`,
  `FromRSCALE`, `Recurrence`, `LabelKey`)
- `github.com/alborzmail/go-recur/rscale/persian.go`,
  `github.com/alborzmail/go-ical`, `github.com/alborzmail/go-webdav`
