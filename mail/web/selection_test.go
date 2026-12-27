package web_test

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// A toolbar action sent with no row named says nothing was selected, and does not act on nothing:
// a reader without script can press a control on a list with no rows, and a page that counts
// "0 messages moved" would send them looking for a change that never happened.
func TestABulkActionWithNoRowsSaysNothingWasSelected(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	for _, tc := range []struct {
		route string
		args  []any
		form  url.Values
	}{
		{"mail.messages.move", []any{"INBOX"}, url.Values{"to": {"Archive"}}},
		{"mail.messages.move", []any{"INBOX"}, nil},
		{"mail.messages.delete", []any{"INBOX"}, nil},
		{"mail.messages.flag", []any{"INBOX"}, url.Values{"action": {"add"}, "flags": {`\Seen`}}},
		{"mail.messages.forward", []any{"INBOX"}, nil},
	} {
		form := url.Values{"next": {a.Path("mail.mailbox", "INBOX")}}
		for k, v := range tc.form {
			form[k] = append(form[k], v...)
		}
		resp := c.Post(t, tc.route, form, tc.args...)
		if resp.StatusCode != http.StatusFound {
			t.Errorf("%s with no rows answered %s", tc.route, resp.Status)
			continue
		}
		if bar := NoticeBar(c.Follow(t, resp.Header.Get("Location"))); !Says(t, bar, "notice.nomessages") {
			t.Errorf("%s with no rows does not say nothing was selected:\n%s", tc.route, bar)
		}
	}
}

// A form with nothing ticked asks for the whole list its next URL names, so a folder with rows exports
// them; a folder with none has nothing to export, and says so rather than refuse with a page of 400.
func TestExportingAnEmptyFolderSaysNothingWasSelected(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	form := url.Values{"next": {a.Path("mail.mailbox", "Archive")}, "ask": {"1"}}
	resp := c.Post(t, "mail.messages.export", form, "Archive")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("exporting an empty folder answered %s", resp.Status)
	}
	if bar := NoticeBar(c.Follow(t, resp.Header.Get("Location"))); !Says(t, bar, "notice.nomessages") {
		t.Errorf("exporting an empty folder does not say nothing was selected:\n%s", bar)
	}
	// The same folder with a row: the export page is offered, as it is meant to be.
	uid := a.IMAP.Append(t, "Archive", "From: x@example.org\r\nTo: "+User+"\r\nSubject: keep\r\n\r\nBody\r\n")
	form.Set("uids", fmt.Sprint(uid))
	if resp := c.Post(t, "mail.messages.export", form, "Archive"); resp.StatusCode != http.StatusOK {
		t.Fatalf("exporting one message answered %s", resp.Status)
	}
}

// The same for a merged list, whose rows name their account.
func TestAMergedBulkActionWithNoRowsSaysNothingWasSelected(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	next := a.Path("mail.mailbox", "Junk", url.Values{"all": {"1"}})
	for _, action := range []string{"move", "read", "unread", "export"} {
		form := url.Values{"next": {next}, "action": {action}, "to": {"INBOX"}}
		resp := c.Post(t, "mail.role.act", form, "Junk")
		if resp.StatusCode != http.StatusFound {
			t.Errorf("the merged %s with no rows answered %s", action, resp.Status)
			continue
		}
		if bar := NoticeBar(c.Follow(t, resp.Header.Get("Location"))); !Says(t, bar, "notice.nomessages") {
			t.Errorf("the merged %s with no rows does not say nothing was selected:\n%s", action, bar)
		}
	}
}

// A row named is the selection: the action counts what it changed.
func TestABulkActionWithRowsStillCountsThem(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	c := a.SignIn(t, User)
	uid := a.IMAP.Append(t, "INBOX", "From: x@example.org\r\nTo: "+User+"\r\nSubject: keep\r\n\r\nBody\r\n")
	form := url.Values{"next": {a.Path("mail.mailbox", "INBOX")}, "to": {"Archive"}, "uids": {fmt.Sprint(uid)}}
	resp := c.Post(t, "mail.messages.move", form, "INBOX")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("moving one message answered %s", resp.Status)
	}
	if bar := NoticeBar(c.Follow(t, resp.Header.Get("Location"))); !Says(t, bar, "notice.movedto", 1, Any) {
		t.Errorf("moving one message does not count it:\n%s", bar)
	}
}
