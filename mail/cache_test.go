package mail

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"git.mehdix.org/alborz/internal/memo"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestStatusUnchangedNeedsEveryField(t *testing.T) {
	n := func(v uint32) *uint32 { return &v }
	full := func() *imap.StatusData {
		return &imap.StatusData{UIDValidity: 1, UIDNext: 10, NumMessages: n(9), NumUnseen: n(2), HighestModSeq: 5}
	}
	if !statusUnchanged(full(), full()) {
		t.Error("identical snapshots read as changed")
	}
	moved := full()
	moved.UIDNext = 11
	if statusUnchanged(full(), moved) {
		t.Error("a new message arriving went unnoticed")
	}
	// Whoever takes the snapshot has to ask for every field compared.
	partial := full()
	partial.UIDNext = 0
	if statusUnchanged(partial, full()) {
		t.Error("a snapshot missing UIDNEXT was accepted")
	}
}

func TestListingCacheStates(t *testing.T) {
	lc := newListingCache(listingKeepFor, memo.NewBackground[Rail](listingFreshFor), newBodyCache(bodyKeepFor))
	lc.storeAt("u", "INBOX", &listingEntry{perPage: 25, total: 3}, lc.epoch("u"))
	lc.storeAt("u", listingView("INBOX", "hello", "", "", "", ""), &listingEntry{perPage: 25}, lc.epoch("u"))
	lc.storeAt("u", "Sent", &listingEntry{perPage: 25}, lc.epoch("u"))

	if e, state := lc.lookup("u", "INBOX", 25); state != listingFresh || e.total != 3 {
		t.Fatalf("a just-stored entry is not fresh: %v", state)
	}
	if _, state := lc.lookup("u", "INBOX", 50); state != listingMiss {
		t.Errorf("a page of another size was served: %v", state)
	}
	lc.entries[listingKey{"u", "INBOX"}].fetched = time.Now().Add(-2 * listingFreshFor)
	if _, state := lc.lookup("u", "INBOX", 25); state != listingStale {
		t.Errorf("an entry past listingFreshFor is not stale: %v", state)
	}
	lc.refresh("u", "INBOX")
	if _, state := lc.lookup("u", "INBOX", 25); state != listingFresh {
		t.Errorf("a refreshed entry is not fresh again: %v", state)
	}
	lc.entries[listingKey{"u", "Sent"}].lastUse = time.Now().Add(-2 * listingKeepFor)
	lc.storeAt("u", "Drafts", &listingEntry{perPage: 25}, lc.epoch("u"))
	if _, state := lc.lookup("u", "Sent", 25); state != listingMiss {
		t.Errorf("an entry unread past listingKeepFor was kept: %v", state)
	}
	if _, state := lc.lookup("u", "INBOX", 25); state == listingMiss {
		t.Errorf("a read entry was swept with it")
	}
	lc.storeAt("u", "Sent", &listingEntry{perPage: 25}, lc.epoch("u"))

	lc.evict("u", "INBOX")
	if _, state := lc.lookup("u", listingView("INBOX", "hello", "", "", "", ""), 25); state != listingMiss {
		t.Errorf("a search over the changed folder survived")
	}
	if _, state := lc.lookup("u", "Sent", 25); state != listingFresh {
		t.Errorf("another folder was dropped with it: %v", state)
	}
}

func TestListingCacheStaysBounded(t *testing.T) {
	lc := newListingCache(listingKeepFor, memo.NewBackground[Rail](listingFreshFor), newBodyCache(bodyKeepFor))
	for i := range maxListingEntries + 10 {
		lc.storeAt("u", listingView("INBOX", fmt.Sprint("q", i), "", "", "", ""), &listingEntry{perPage: 25}, lc.epoch("u"))
	}
	if n := len(lc.entries); n != maxListingEntries {
		t.Errorf("a crawler minted %d entries; the cap is %d", n, maxListingEntries)
	}
}

func TestListingTakesFlagsInPlace(t *testing.T) {
	lc := newListingCache(listingKeepFor, memo.NewBackground[Rail](listingFreshFor), newBodyCache(bodyKeepFor))
	unseen := uint32(2)
	status := &MailboxStatus{StatusData: &imap.StatusData{Mailbox: "INBOX", NumUnseen: &unseen}}
	sb := Rail{Statuses: map[string]*MailboxStatus{"INBOX": status}, Active: status, Inbox: status}
	row := func(uid imap.UID, seq uint32) IMAPMessage {
		return IMAPMessage{Mailbox: "INBOX", FetchMessageBuffer: &imapclient.FetchMessageBuffer{UID: uid, SeqNum: seq}}
	}
	lc.storeAt("u", "INBOX", &listingEntry{perPage: 25, sb: sb, msgs: []IMAPMessage{row(7, 1), row(8, 2)}}, lc.epoch("u"))

	lc.markSeen("u", "INBOX", 7)
	e, _ := lc.lookup("u", "INBOX", 25)
	if !e.msgs[0].HasFlag(imap.FlagSeen) || e.msgs[1].HasFlag(imap.FlagSeen) {
		t.Errorf("reading uid 7 marked the wrong row: %v %v", e.msgs[0].Flags, e.msgs[1].Flags)
	}
	if n := *e.sb.Statuses["INBOX"].NumUnseen; n != 1 {
		t.Errorf("unseen after one read: %d", n)
	}

	lc.setFlags("u", "INBOX", 2, []imap.Flag{imap.FlagSeen, imap.FlagFlagged})
	e, _ = lc.lookup("u", "INBOX", 25)
	if !e.msgs[1].HasFlag(imap.FlagFlagged) || !e.msgs[1].HasFlag(imap.FlagSeen) {
		t.Errorf("the announced flags did not land on seq 2: %v", e.msgs[1].Flags)
	}
	if n := *e.sb.Active.NumUnseen; n != 0 {
		t.Errorf("unseen after the server read seq 2: %d", n)
	}

	// An expunge renumbers: seq 1 may name another message now.
	lc.stale("u", "INBOX")
	lc.setFlags("u", "INBOX", 1, []imap.Flag{imap.FlagFlagged})
	e, _ = lc.lookup("u", "INBOX", 25)
	if e.msgs[0].HasFlag(imap.FlagFlagged) {
		t.Errorf("a stale page took flags by sequence number: %v", e.msgs[0].Flags)
	}
}

func TestPinAnnouncementEvictsFolderNeighbours(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after []imap.Flag
		stale         bool
	}{
		{name: "add", after: []imap.Flag{PinFlag}},
		{name: "remove", before: []imap.Flag{PinFlag}},
		{name: "add stale", after: []imap.Flag{PinFlag}, stale: true},
		{name: "remove stale", before: []imap.Flag{PinFlag}, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bc := newBodyCache(bodyKeepFor)
			lc := newListingCache(listingKeepFor, memo.NewBackground[Rail](listingFreshFor), bc)
			row := IMAPMessage{Mailbox: "INBOX", FetchMessageBuffer: &imapclient.FetchMessageBuffer{UID: 7, SeqNum: 1, Flags: tc.before}}
			lc.storeAt("u", "INBOX", &listingEntry{perPage: 25, msgs: []IMAPMessage{row}}, lc.epoch("u"))
			key := bodyKey{"u", "INBOX", 1, 7}
			bc.entries[key] = &cachedBody{
				parts: map[string]*imapclient.FetchMessageBuffer{"part": {UID: 7, Flags: tc.before}},
				place: &Place{Position: 1}, placeKey: "key",
			}
			if tc.stale {
				lc.stale("u", "INBOX")
			}

			lc.setFlags("u", "INBOX", 1, tc.after)
			if _, state := lc.lookup("u", "INBOX", 25); state != listingMiss {
				t.Errorf("the plain folder entry survived a pin announcement: %v", state)
			}
			if tc.stale {
				if bc.entries[key] != nil {
					t.Error("the stale body survived a pin announcement")
				}
				return
			}
			if bc.entries[key].place != nil {
				t.Error("the body kept its pre-pin place")
			}
			if got, want := flagIn(bc.entries[key].parts["part"].Flags, PinFlag), flagIn(tc.after, PinFlag); got != want {
				t.Errorf("the cached body pin is %v, want %v", got, want)
			}
		})
	}
}

func TestPinAnnouncementWithoutCachedRowEvictsPlaces(t *testing.T) {
	bc := newBodyCache(bodyKeepFor)
	lc := newListingCache(listingKeepFor, memo.NewBackground[Rail](listingFreshFor), bc)
	lc.storeAt("u", "INBOX", &listingEntry{perPage: 25}, lc.epoch("u"))
	key := bodyKey{"u", "INBOX", 1, 7}
	bc.entries[key] = &cachedBody{
		parts: map[string]*imapclient.FetchMessageBuffer{"part": {UID: 7, Flags: []imap.Flag{PinFlag}}},
		place: &Place{Position: 1}, placeKey: "key",
	}

	lc.setFlags("u", "INBOX", 1, nil)
	if _, state := lc.lookup("u", "INBOX", 25); state != listingMiss {
		t.Errorf("the folder entry survived an uncached unpin: %v", state)
	}
	if bc.entries[key] != nil {
		t.Error("the cached body survived an uncached unpin")
	}
}

// A list held for newer_than: is another list once midnight has passed; one
// with no date, or a fixed one, is the same list.
func TestARelativeDateListTurnsWithTheDay(t *testing.T) {
	evening := time.Date(2026, 9, 29, 23, 0, 0, 0, time.Local)
	morning := evening.Add(2 * time.Hour)
	if a, b := queryDays("newer_than:2d", evening), queryDays("newer_than:2d", morning); a == "" || a == b {
		t.Errorf("newer_than:2d resolves to %q in the evening and %q the next morning", a, b)
	}
	if a, b := queryDays("after:2026/01/01", evening), queryDays("after:2026/01/01", morning); a == "" || a != b {
		t.Errorf("a fixed date resolves to %q and then %q", a, b)
	}
	if got := queryDays("subject:plans", evening); got != "" {
		t.Errorf("a query without a date names the days %q", got)
	}
}

func TestRefreshClearsChanged(t *testing.T) {
	lc := newListingCache(time.Minute, nil, nil)
	e := &listingEntry{perPage: 20, fetched: time.Now().Add(-time.Hour), changed: true}
	lc.mu.Lock()
	lc.entries[listingKey{"user@example.com", "INBOX"}] = e
	lc.mu.Unlock()
	lc.refresh("user@example.com", "INBOX")
	if e.changed {
		t.Error("a confirmed-unchanged entry kept its changed mark")
	}
	if _, state := lc.lookup("user@example.com", "INBOX", 20); state != listingFresh {
		t.Errorf("state = %v, want listingFresh", state)
	}
}

func TestMergedKeyNamesUnmergedForEveryRole(t *testing.T) {
	s := &Settings{Unmerged: []string{"Sent"}}
	for _, role := range []string{"INBOX", "Sent", "Drafts", "Junk"} {
		if key := mergedKey(role, listingSpec{}, s); !strings.Contains(key, "|unmerged=Sent") {
			t.Errorf("role %s: key %q does not name Unmerged", role, key)
		}
	}
	// MergedIn belongs to the inbox only.
	joined := mergedKey("Sent", listingSpec{}, &Settings{MergedIn: []string{"Archive"}})
	if strings.Contains(joined, "|join=") {
		t.Errorf("non-inbox key %q names MergedIn", joined)
	}
}
