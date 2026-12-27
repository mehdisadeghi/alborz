package web_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "git.mehdix.org/alborz/internal/alborztest"
	"github.com/emersion/go-ical"
	"github.com/emersion/go-message"
	gomail "github.com/emersion/go-message/mail"
)

type sentCalendar struct {
	to      []string
	subject string
	method  string
	event   *ical.Component
	cal     *ical.Calendar
}

func sentCalendars(t *testing.T, raws []string) []sentCalendar {
	t.Helper()
	var out []sentCalendar
	for _, raw := range raws {
		entity, err := message.Read(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("reading a sent message: %v", err)
		}
		header := gomail.Header{Header: entity.Header}
		subject, _ := header.Subject()
		var to []string
		addrs, _ := header.AddressList("To")
		for _, a := range addrs {
			to = append(to, a.Address)
		}
		entity.Walk(func(_ []int, part *message.Entity, err error) error {
			if err != nil {
				return err
			}
			if mediaType, _, _ := part.Header.ContentType(); mediaType != "text/calendar" {
				return nil
			}
			cal, err := ical.NewDecoder(part.Body).Decode()
			if err != nil {
				t.Fatalf("reading a sent calendar: %v", err)
			}
			method, _ := cal.Props.Text(ical.PropMethod)
			out = append(out, sentCalendar{to: to, subject: subject, method: method, event: cal.Events()[0].Component, cal: cal})
			return nil
		})
	}
	return out
}

func calendarMail(from, subject, method, body string) string {
	return "From: " + from + "\r\nTo: " + User + "\r\nSubject: " + subject +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/calendar; charset=utf-8; method=" + method +
		"\r\n\r\n" + strings.ReplaceAll(body, "\n", "\r\n")
}

func prop(comp *ical.Component, name string) string {
	if p := comp.Props.Get(name); p != nil {
		return p.Value
	}
	return ""
}

func attendees(comp *ical.Component) []string {
	var out []string
	for _, p := range comp.Props.Values(ical.PropAttendee) {
		out = append(out, strings.TrimPrefix(strings.ToLower(p.Value), "mailto:"))
	}
	return out
}

func created(t *testing.T, resp *Response) {
	t.Helper()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("saving the event answered %s", resp.Status)
	}
}

func TestAnOrganizerKeepsAttendeesInformed(t *testing.T) {
	t.Parallel()
	sent := SMTP(t)
	a, c := SignedIn(t, User, WithSMTP(sent))
	u, _ := url.Parse(a.URL)
	c.HTTP.Jar.SetCookies(u, []*http.Cookie{{Name: "alborz_tz", Value: "Europe/Berlin"}})
	coll := Here + c.CreateCalendar(t, "Plans", "")

	form := url.Values{"summary": {"Review"}, "start": {"2026-10-05T10:00"}, "end": {"2026-10-05T11:00"}, "start-calendar": {"gregorian"}, "end-calendar": {"gregorian"},
		"calendar": {User + "|" + coll}, "attendees": {"b@example.org\nc@example.org"}}
	created(t, c.Post(t, "calendar.event.create", form))
	got := sentCalendars(t, sent.All())
	if len(got) != 1 || got[0].method != "REQUEST" {
		t.Fatalf("creating the event sent %d calendars, want one REQUEST", len(got))
	}
	// A new event is named after the UID it is given.
	event := coll + prop(got[0].event, ical.PropUID) + ".ics"
	if seq := prop(got[0].event, ical.PropSequence); seq != "0" {
		t.Errorf("the first REQUEST carries SEQUENCE %q, want 0", seq)
	}
	zoned := false
	for _, child := range got[0].cal.Children {
		if child.Name == ical.CompTimezone && prop(child, ical.PropTimezoneID) == "Europe/Berlin" {
			zoned = true
		}
	}
	if !zoned {
		t.Errorf("the REQUEST names Europe/Berlin but carries no VTIMEZONE for it")
	}

	step := func(change url.Values) []sentCalendar {
		t.Helper()
		was := len(sent.All())
		maps.Copy(form, change)
		if resp := c.Post(t, "calendar.event.update", form, event); resp.StatusCode != http.StatusFound {
			t.Fatalf("updating the event answered %s", resp.Status)
		}
		return sentCalendars(t, sent.All()[was:])
	}
	byMethod := func(cals []sentCalendar, method string) *sentCalendar {
		for i := range cals {
			if cals[i].method == method {
				return &cals[i]
			}
		}
		t.Fatalf("no %s among %d calendars sent", method, len(cals))
		return nil
	}

	dropped := step(url.Values{"attendees": {"b@example.org"}})
	cancel := byMethod(dropped, "CANCEL")
	if strings.Join(cancel.to, ",") != "c@example.org" || strings.Join(attendees(cancel.event), ",") != "c@example.org" {
		t.Errorf("the CANCEL went to %v naming %v, want c@example.org alone", cancel.to, attendees(cancel.event))
	}
	if prop(cancel.event, ical.PropOrganizer) != "mailto:"+User {
		t.Errorf("the CANCEL names organizer %q", prop(cancel.event, ical.PropOrganizer))
	}
	if status := prop(cancel.event, ical.PropStatus); status != "" {
		t.Errorf("uninviting one attendee sent STATUS %q; that cancels the meeting", status)
	}
	if seq := prop(cancel.event, ical.PropSequence); seq != "1" {
		t.Errorf("the CANCEL carries SEQUENCE %q, want 1", seq)
	}
	if req := byMethod(dropped, "REQUEST"); strings.Join(req.to, ",") != "b@example.org" || prop(req.event, ical.PropSequence) != "1" {
		t.Errorf("the update went to %v at SEQUENCE %q, want b@example.org at 1", req.to, prop(req.event, ical.PropSequence))
	}

	if req := byMethod(step(url.Values{"start": {"2026-10-05T12:00"}, "end": {"2026-10-05T13:00"}}), "REQUEST"); prop(req.event, ical.PropSequence) != "2" {
		t.Errorf("moving the meeting sent SEQUENCE %q, want 2", prop(req.event, ical.PropSequence))
	}
	if req := byMethod(step(url.Values{"summary": {"Review, renamed"}}), "REQUEST"); prop(req.event, ical.PropSequence) != "2" {
		t.Errorf("renaming the meeting sent SEQUENCE %q, want it kept at 2", prop(req.event, ical.PropSequence))
	}

	was := len(sent.All())
	if resp := c.Post(t, "calendar.event.delete", nil, event); resp.StatusCode != http.StatusFound {
		t.Fatalf("deleting the event answered %s", resp.Status)
	}
	deleted := sentCalendars(t, sent.All()[was:])
	if len(deleted) != 1 {
		t.Fatalf("deleting the meeting sent %d calendars, want one CANCEL", len(deleted))
	}
	cancel = &deleted[0]
	if cancel.method != "CANCEL" || strings.Join(cancel.to, ",") != "b@example.org" {
		t.Fatalf("deleting sent %s to %v, want CANCEL to b@example.org", cancel.method, cancel.to)
	}
	if prop(cancel.event, ical.PropStatus) != "CANCELLED" || prop(cancel.event, ical.PropSequence) != "3" ||
		strings.Join(attendees(cancel.event), ",") != "b@example.org" {
		t.Errorf("the CANCEL carries STATUS %q, SEQUENCE %q, attendees %v; want CANCELLED, 3, b@example.org",
			prop(cancel.event, ical.PropStatus), prop(cancel.event, ical.PropSequence), attendees(cancel.event))
	}
}

// RFC 5546 4.4.2, the request for one instance, sent to an identity of the account.
const instanceRequest = `BEGIN:VCALENDAR
METHOD:REQUEST
PRODID:-//Example/ExampleCalendarClient//EN
VERSION:2.0
BEGIN:VEVENT
UID:guid-1@example.com
RECURRENCE-ID:19970701T210000Z
SEQUENCE:1
ORGANIZER:mailto:a@example.com
ATTENDEE;ROLE=CHAIR;PARTSTAT=ACCEPTED:mailto:a@example.com
ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:alias@test.localdomain
ATTENDEE:mailto:c@example.com
DESCRIPTION:IETF-C&S Conference Call
CLASS:PUBLIC
SUMMARY:IETF Calendaring Working Group Meeting
DTSTART:19970703T210000Z
DTEND:19970703T220000Z
LOCATION:Conference Call
DTSTAMP:19970626T093000Z
STATUS:CONFIRMED
END:VEVENT
END:VCALENDAR
`

func TestAnInvitationIsAnsweredAsInvited(t *testing.T) {
	t.Parallel()
	sent := SMTP(t)
	a, c := SignedIn(t, User, WithSMTP(sent))
	if resp := c.Post(t, "mail.account", url.Values{"identities": {"Alias <alias@test.localdomain>"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("saving the identity answered %s", resp.Status)
	}
	uid := a.IMAP.Append(t, "INBOX", calendarMail("a@example.com", "Moved", "REQUEST", instanceRequest))

	if resp := c.Post(t, "calendar.invite", url.Values{"status": {"ACCEPTED"}}, "INBOX", uid); resp.StatusCode != http.StatusFound {
		t.Fatalf("answering answered %s", resp.Status)
	}
	got := sentCalendars(t, []string{sent.Last()})
	if len(got) != 1 || got[0].method != "REPLY" {
		t.Fatalf("answering sent %d calendars, want one REPLY", len(got))
	}
	reply := got[0].event
	if who := attendees(reply); strings.Join(who, ",") != "alias@test.localdomain" {
		t.Errorf("the REPLY answers as %v, want the invited alias@test.localdomain", who)
	}
	if seq, rid := prop(reply, ical.PropSequence), prop(reply, ical.PropRecurrenceID); seq != "1" || rid != "19970701T210000Z" {
		t.Errorf("the REPLY carries SEQUENCE %q RECURRENCE-ID %q, want the request's 1 and 19970701T210000Z", seq, rid)
	}
}

func TestAnAnswerIsRecordedOnTheEvent(t *testing.T) {
	t.Parallel()
	sent := SMTP(t)
	a, c := SignedIn(t, User, WithSMTP(sent))
	coll := c.CreateCalendar(t, "Plans", "")
	form := url.Values{"summary": {"Review"}, "start": {"2026-10-05T10:00"}, "end": {"2026-10-05T11:00"}, "start-calendar": {"gregorian"}, "end-calendar": {"gregorian"},
		"calendar": {User + "|" + Here + coll}, "attendees": {"b@example.org"}}
	created(t, c.Post(t, "calendar.event.create", form))
	eventUID := prop(sentCalendars(t, sent.All())[0].event, ical.PropUID)

	reply := fmt.Sprintf(`BEGIN:VCALENDAR
PRODID:-//Example/ExampleCalendarClient//EN
METHOD:REPLY
VERSION:2.0
BEGIN:VEVENT
ATTENDEE;PARTSTAT=ACCEPTED:mailto:b@example.org
ORGANIZER:mailto:%s
UID:%s
SEQUENCE:0
DTSTAMP:%s
END:VEVENT
END:VCALENDAR
`, User, eventUID, time.Now().UTC().Format("20060102T150405Z"))
	uid := a.IMAP.Append(t, "INBOX", calendarMail("b@example.org", "Accepted: Review", "REPLY", reply))

	if resp := c.Post(t, "calendar.frommessage", url.Values{"mbox": {"INBOX"}, "uid": {fmt.Sprint(uid)}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("recording the answer answered %s", resp.Status)
	}
	// A new event is named after the UID it is given.
	stored := a.DAV(t, http.MethodGet, coll+eventUID+".ics", nil, "").Text
	cal, err := ical.NewDecoder(strings.NewReader(stored)).Decode()
	if err != nil {
		t.Fatalf("reading the stored event: %v\n%s", err, stored)
	}
	for _, p := range cal.Events()[0].Props.Values(ical.PropAttendee) {
		if strings.EqualFold(p.Value, "mailto:b@example.org") && p.Params.Get("PARTSTAT") != "ACCEPTED" {
			t.Errorf("b@example.org's answer on the stored event is %q, want ACCEPTED", p.Params.Get("PARTSTAT"))
		}
	}
}

func TestAnIcsAttachmentIsImported(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	coll := c.CreateCalendar(t, "Plans", "")
	raw := "From: eve@example.org\r\nTo: " + User + "\r\nSubject: The plan\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=b1\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nAttached.\r\n" +
		"--b1\r\nContent-Type: text/calendar; charset=utf-8\r\nContent-Disposition: attachment; filename=\"plan.ics\"\r\n\r\n" +
		Event("imported", "Imported") + "--b1--\r\n"
	uid := a.IMAP.Append(t, "INBOX", raw)

	form := url.Values{"mbox": {"INBOX"}, "uid": {fmt.Sprint(uid)}, "part": {"2"}, "calendar": {User + "|" + Here + coll}}
	if resp := c.Post(t, "calendar.fromattachment", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("importing the attachment answered %s", resp.Status)
	}
	if resp := a.DAV(t, http.MethodGet, coll+"imported.ics", nil, ""); resp.StatusCode != http.StatusOK || !strings.Contains(resp.Text, "Imported") {
		t.Errorf("the imported event is not in the calendar: %s", resp.Status)
	}
}

// A server advertising calendar-auto-schedule sends the invitations itself (RFC 6638 2).
func TestAServerThatSchedulesSendsTheInvitations(t *testing.T) {
	t.Parallel()
	personal := DAVHome + "personal/"
	d := DAV(t, Calendar(personal, "Personal"), Schedules())
	sent := SMTP(t)
	c := Alborz(t, WithDAV(d), WithSMTP(sent)).SignIn(t, User)
	coll := Here + c.CreateCalendar(t, "Plans", "")

	form := url.Values{"summary": {"Review"}, "start": {"2026-10-05T10:00"}, "end": {"2026-10-05T11:00"}, "start-calendar": {"gregorian"}, "end-calendar": {"gregorian"},
		"calendar": {User + "|" + d.At() + personal}, "attendees": {"b@example.org"}}
	created(t, c.Post(t, "calendar.event.create", form))
	if got := sent.All(); len(got) != 0 {
		t.Fatalf("saving on a scheduling server sent %d messages, want none", len(got))
	}

	form.Set("calendar", User+"|"+coll)
	created(t, c.Post(t, "calendar.event.create", form))
	if got := sentCalendars(t, sent.All()); len(got) != 1 || got[0].method != "REQUEST" {
		t.Fatalf("saving on a calendar on alborz sent %d calendars, want one REQUEST", len(got))
	}
}

// A reply the event cannot take, as one stamped with no date, is refused with the reason, and the event
// stays as it was.
func TestAMessageTheEventCannotTakeIsRefused(t *testing.T) {
	t.Parallel()
	sent := SMTP(t)
	a, c := SignedIn(t, User, WithSMTP(sent))
	coll := c.CreateCalendar(t, "Plans", "")
	form := url.Values{"summary": {"Review"}, "start": {"2026-10-05T10:00"}, "end": {"2026-10-05T11:00"}, "start-calendar": {"gregorian"}, "end-calendar": {"gregorian"},
		"calendar": {User + "|" + Here + coll}, "attendees": {"b@example.org"}}
	created(t, c.Post(t, "calendar.event.create", form))
	eventUID := prop(sentCalendars(t, sent.All())[0].event, ical.PropUID)
	before := a.DAV(t, http.MethodGet, coll+eventUID+".ics", nil, "").Text

	for _, tc := range []struct{ method, stamp string }{
		{"REPLY", "yesterday"},
	} {
		message := fmt.Sprintf("BEGIN:VCALENDAR\nPRODID:-//Example//EN\nMETHOD:%s\nVERSION:2.0\nBEGIN:VEVENT\n"+
			"ATTENDEE;PARTSTAT=ACCEPTED:mailto:b@example.org\nORGANIZER:mailto:%s\nUID:%s\nSEQUENCE:0\nDTSTAMP:%s\n"+
			"END:VEVENT\nEND:VCALENDAR\n", tc.method, User, eventUID, tc.stamp)
		uid := a.IMAP.Append(t, "INBOX", calendarMail("b@example.org", "Accepted: Review", tc.method, message))
		resp := c.Post(t, "calendar.frommessage", url.Values{"mbox": {"INBOX"}, "uid": {fmt.Sprint(uid)}})
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: applying the message answered %s", tc.method, resp.Status)
		}
	}
	if after := a.DAV(t, http.MethodGet, coll+eventUID+".ics", nil, ""); after.StatusCode != http.StatusOK || after.Text != before {
		t.Errorf("the refused messages changed the event (%s)", after.Status)
	}
}

// A calendar alborz cannot take, of a method it does not handle or that does not parse, is refused with the
// reason on both of the message's buttons.
func TestACalendarThatDoesNotReadIsRefused(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	coll := c.CreateCalendar(t, "Plans", "")
	for _, tc := range []struct{ method, body string }{
		{"COUNTER", "BEGIN:VCALENDAR\nPRODID:-//Example//EN\nMETHOD:COUNTER\nVERSION:2.0\nBEGIN:VEVENT\nUID:x\nDTSTAMP:20260901T080000Z\nEND:VEVENT\nEND:VCALENDAR\n"},
		{"REQUEST", "BEGIN:VCALENDAR\nMETHOD:REQUEST\nBEGIN:VEVENT\nUID:x\nSUMMARY\n"},
	} {
		uid := fmt.Sprint(a.IMAP.Append(t, "INBOX", calendarMail("b@example.org", "Plan", tc.method, tc.body)))
		for _, post := range []func() *Response{
			func() *Response {
				return c.Post(t, "calendar.frommessage", url.Values{"mbox": {"INBOX"}, "uid": {uid}, "calendar": {User + "|" + Here + coll}})
			},
			func() *Response {
				return c.Post(t, "calendar.invite", url.Values{"status": {"ACCEPTED"}}, "INBOX", uid)
			},
		} {
			resp := post()
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("%s: the button answered %s, want a redirect", tc.method, resp.Status)
			}
			if bar := NoticeBar(c.Follow(t, resp.Header.Get("Location"))); !Says(t, bar, "invite.unreadable", Any) {
				t.Errorf("%s: the page after does not say why:\n%s", tc.method, bar)
			}
		}
	}
}

func TestCancellationDoesNotSelectASubstringUID(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	coll := c.CreateCalendar(t, "Identity", "")
	before := strings.Replace(Event("prefix-event-123", "Keep me"), "BEGIN:VEVENT\r\n", "BEGIN:VEVENT\r\nORGANIZER:mailto:b@example.org\r\n", 1)
	a.Put(t, coll+"keep.ics", "text/calendar", before)
	msg := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:test\nMETHOD:CANCEL\nBEGIN:VEVENT\nUID:event-123\nORGANIZER:mailto:b@example.org\nSEQUENCE:1\nDTSTAMP:20260902T100000Z\nEND:VEVENT\nEND:VCALENDAR\n"
	uid := a.IMAP.Append(t, "INBOX", calendarMail("b@example.org", "Cancelled", "CANCEL", msg))
	c.Post(t, "calendar.frommessage", url.Values{"mbox": {"INBOX"}, "uid": {fmt.Sprint(uid)}})
	got := a.DAV(t, http.MethodGet, coll+"keep.ics", nil, "")
	if got.StatusCode != 200 || got.Text != before {
		t.Fatalf("unrelated event changed: %s %s", got.Status, got.Text)
	}
}

func TestInvitationRefusesAConcurrentEdit(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"REQUEST", "CANCEL", "PUBLISH"} {
		t.Run(method, func(t *testing.T) {
			coll := DAVHome + "identity/"
			at := coll + "event-123.ics"
			before := strings.Replace(Event("event-123", "Original"), "BEGIN:VEVENT\r\n", "BEGIN:VEVENT\r\nORGANIZER:mailto:b@example.org\r\n", 1)
			opts := []DAVOption{Calendar(coll, "Identity")}
			if method != "PUBLISH" {
				opts = append(opts, Object(at, before))
			}
			d := DAV(t, opts...)
			var attempts atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "PUT" || r.Method == "DELETE" {
					attempts.Add(1)
					safe := r.Header.Get("If-Match") == `"1"`
					if method == "PUBLISH" {
						safe = r.Header.Get("If-None-Match") == "*"
					}
					if safe {
						http.Error(w, "changed by another client", http.StatusPreconditionFailed)
						return
					}
				}
				d.ServeHTTP(w, r)
			}))
			defer proxy.Close()
			a, c := SignedIn(t, User, Upstream(Domain, "caldav+insecure://"+strings.TrimPrefix(proxy.URL, "http://")+"/dav"), NoCache())
			msg := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:test\nMETHOD:" + method + "\nBEGIN:VEVENT\nUID:event-123\nORGANIZER:mailto:b@example.org\nSEQUENCE:1\nDTSTAMP:20260902T100000Z\nDTSTART:20260915T100000Z\nDTEND:20260915T110000Z\nSUMMARY:Incoming\nEND:VEVENT\nEND:VCALENDAR\n"
			uid := a.IMAP.Append(t, "INBOX", calendarMail("b@example.org", "Incoming", method, msg))
			resp := c.Post(t, "calendar.frommessage", url.Values{"mbox": {"INBOX"}, "uid": {fmt.Sprint(uid)}, "calendar": {User + "|" + At(proxy.URL) + coll}})
			if attempts.Load() != 1 {
				t.Fatalf("mutation attempts: %d (%s)", attempts.Load(), resp.Status)
			}
			if len(d.Puts()) != 0 {
				t.Errorf("incoming message overwrote concurrent edit: %v", d.Puts())
			}
		})
	}
}
