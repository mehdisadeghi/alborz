package web_test

import (
	"net/http"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// An import into a calendar that holds one kind only names the objects of another kind
// together, not one by one with the server's raw answer.
func TestAnImportNamesTheKindTheCalendarDoesNotHold(t *testing.T) {
	t.Parallel()
	_, c := SignedIn(t, User)
	plans := Here + c.CreateCalendar(t, "Plans", "events")

	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//test//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:one\r\nDTSTAMP:20260901T080000Z\r\nDTSTART:20260915T100000Z\r\nSUMMARY:One\r\nEND:VEVENT\r\n" +
		"BEGIN:VTODO\r\nUID:two\r\nDTSTAMP:20260901T080000Z\r\nSUMMARY:Two\r\nEND:VTODO\r\n" +
		"BEGIN:VTODO\r\nUID:three\r\nDTSTAMP:20260901T080000Z\r\nSUMMARY:Three\r\nEND:VTODO\r\n" +
		"END:VCALENDAR\r\n"
	resp := c.Upload(t, "calendar.collection.import", nil,
		[]File{{Field: "file", Name: "plan.ics", Body: strings.NewReader(ics)}}, plans)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the import answered %s, want a redirect", resp.Status)
	}
	notice := NoticeBar(c.Follow(t, resp.Header.Get("Location")))
	for _, want := range []string{"1 of 3 saved", "2 tasks the calendar does not hold"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice is %q, want it to say %q", notice, want)
		}
	}
	if strings.Contains(notice, "Conflict") || strings.Contains(notice, "xmlns") {
		t.Errorf("the notice quotes the server's raw answer: %q", notice)
	}
}
