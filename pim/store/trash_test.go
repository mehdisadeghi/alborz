package store

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.mehdix.org/alborz/internal/seal"
)

// deleted puts an event in a calendar and deletes it, leaving one trash entry.
func deleted(t *testing.T, s *Store, owner, collection, name string, data string) {
	t.Helper()
	h := s.Handler()
	coll := HomePath(Calendar, owner) + collection + "/"
	if got := serve(t, h, owner, "MKCALENDAR", coll, ""); got != http.StatusCreated && got != http.StatusMethodNotAllowed {
		t.Fatalf("create calendar: %d", got)
	}
	put := func() {
		r := httptest.NewRequest(http.MethodPut, coll+name, strings.NewReader(data))
		r.Header.Set("Content-Type", "text/calendar")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(As(r.Context(), owner)))
		if w.Code != http.StatusCreated && w.Code != http.StatusNoContent {
			t.Fatalf("put %s: %d", name, w.Code)
		}
	}
	put()
	if got := serve(t, h, owner, http.MethodDelete, coll+name, ""); got != http.StatusNoContent {
		t.Fatalf("delete %s: %d", name, got)
	}
}

// A delete leaves the object in the trash, and a restore puts it back.
func TestDeletedObjectIsRestorable(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	deleted(t, s, owner, "work", "e1.ics", event)

	entries, err := s.Trash(owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("trash = %+v, want one entry", entries)
	}
	e := entries[0]
	if e.Name != "e1.ics" || e.UID != "e1" || e.Collection.ID != "work" {
		t.Errorf("entry = %+v", e)
	}
	if e.DeletedBy != owner || e.Guest {
		t.Errorf("deleted by %q, guest %v; want the owner's own", e.DeletedBy, e.Guest)
	}

	obj, err := s.RestoreFromTrash(owner, e.ID, owner, time.Now().UTC())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if obj.Name != "e1.ics" || obj.ETag != ETagOf([]byte(event)) {
		t.Errorf("restored %+v", obj)
	}
	if left, _ := s.Trash(owner); len(left) != 0 {
		t.Errorf("trash still holds %+v", left)
	}
	if got, err := s.Object(Ref{Owner: owner, ID: "work"}, "e1.ics"); err != nil || got.UID != "e1" {
		t.Errorf("object back = %+v, %v", got, err)
	}
}

// A restore keeps the name's extension and never overwrites what took the name.
func TestRestoreKeepsTheExtension(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	deleted(t, s, owner, "work", "e1.ics", event)
	entries, _ := s.Trash(owner)
	// Another object takes the name in the meantime.
	if _, err := s.PutObject(Ref{Owner: owner, ID: "work"}, "e1.ics", "other", []byte(event), nil, owner); err != nil {
		t.Fatal(err)
	}
	obj, err := s.RestoreFromTrash(owner, entries[0].ID, owner, time.Now().UTC())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if obj.Name == "e1.ics" || !strings.HasSuffix(obj.Name, ".ics") || !strings.HasPrefix(obj.Name, "e1-") {
		t.Errorf("restored as %q, want e1-<id>.ics", obj.Name)
	}
}

// A collection deleted after its object keeps the entry, and a restore remakes the collection.
func TestRestoreRemakesItsCollection(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	deleted(t, s, owner, "work", "e1.ics", event)
	entries, _ := s.Trash(owner)
	if err := s.Delete(Ref{Owner: owner, ID: "work"}); err != nil {
		t.Fatal(err)
	}
	obj, err := s.RestoreFromTrash(owner, entries[0].ID, owner, time.Now().UTC())
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if obj.Name != "e1.ics" {
		t.Errorf("restored as %q", obj.Name)
	}
	c, err := s.Collection(Ref{Owner: owner, ID: "work"})
	if err != nil || c.Kind != Calendar {
		t.Errorf("collection remade = %+v, %v", c, err)
	}
}

// A delete through a share lands in the owner's trash, marked as coming through the share, and the
// sharee cannot read it.
func TestAShareeCannotReadTheOwnersTrash(t *testing.T) {
	s := open(t)
	const owner, guest = "owner@example.org", "guest@example.org"
	deleted(t, s, owner, "work", "e1.ics", event)
	if _, err := s.PutObject(Ref{Owner: owner, ID: "work"}, "e2.ics", "e2", []byte(event), nil, owner); err != nil {
		t.Fatal(err)
	}
	if err := s.PutShare(Share{Owner: owner, Collection: "work", To: guest, Write: true, Accepted: true}); err != nil {
		t.Fatal(err)
	}
	ref := Ref{Owner: owner, ID: "work"}
	if err := s.RemoveObject(ref, "e2.ics", nil, guest); err != nil {
		t.Fatalf("the sharee's delete: %v", err)
	}
	entries, err := s.Trash(owner)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Name == "e2.ics" {
			found = true
			if !e.Guest || e.DeletedBy != guest {
				t.Errorf("entry = %+v, want it marked as the sharee's", e)
			}
		}
	}
	if !found {
		t.Fatal("the sharee's delete left no entry in the owner's trash")
	}
}

// An object of a collection filled from a feed is not kept: it comes back from the feed.
func TestAFedCollectionKeepsNoTrash(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	c := Collection{ID: "feed", Owner: owner, Kind: Calendar, Name: "Feed", Feed: &Feed{URL: "https://example.org/c.ics"}}
	if _, err := s.Create(c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutObject(Ref{Owner: owner, ID: "feed"}, "e1.ics", "e1", []byte(event), nil, owner); err == nil {
		// A feed's objects are written by the fetcher, which shares the owner's name; the write may be refused.
	}
	entries, err := s.Trash(owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("a fed collection kept %+v", entries)
	}
}

// With the account's encryption on, an entry is sealed to the account's own key: only that key at hand
// opens it, and another account never sees it.
func TestTrashIsSealedToTheOwner(t *testing.T) {
	s, ring := openRing(t)
	const owner, other = "owner@example.org", "other@example.org"
	own := bytes.Repeat([]byte{7}, seal.KeySize)
	release, err := ring.Hold(ring.Name(owner), own, true)
	if err != nil {
		t.Fatal(err)
	}
	deleted(t, s, owner, "work", "e1.ics", event)
	entries, err := s.Trash(owner)
	if err != nil || len(entries) != 1 {
		t.Fatalf("held key: %d entries, %v", len(entries), err)
	}
	if got, _ := s.Trash(other); len(got) != 0 {
		t.Errorf("another account reads %+v", got)
	}
	release()
	if got, _ := s.Trash(owner); len(got) != 0 {
		t.Errorf("with no key at hand the trash opened: %+v", got)
	}
	release, err = ring.Hold(ring.Name(owner), own, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if got, err := s.Trash(owner); err != nil || len(got) != 1 {
		t.Fatalf("key back: %d entries, %v", len(got), err)
	}
}

// The room keeps the newest entries, and entries arriving through a share never push the owner's out.
func TestTrashRoomKeepsTheNewest(t *testing.T) {
	s := open(t)
	s.SetTrashLimit(1<<20, 3)
	const owner = "owner@example.org"
	for _, name := range []string{"a.ics", "b.ics", "c.ics"} {
		deleted(t, s, owner, "work", name, strings.Replace(event, "e1", strings.TrimSuffix(name, ".ics"), 1))
	}
	if entries, _ := s.Trash(owner); len(entries) != 3 {
		t.Fatalf("trash = %d entries, want the room's three", len(entries))
	}
	deleted(t, s, owner, "work", "d.ics", strings.Replace(event, "e1", "d", 1))
	entries, _ := s.Trash(owner)
	if len(entries) != 3 {
		t.Fatalf("trash grew to %d entries", len(entries))
	}
	for _, e := range entries {
		if e.Name == "a.ics" {
			t.Errorf("the oldest stayed while the room was full: %+v", entries)
		}
	}
}

// A sharee's churn cannot push out what the owner deleted.
func TestShareChurnCannotEvictTheOwnersTrash(t *testing.T) {
	s := open(t)
	s.SetTrashLimit(1<<20, 4)
	const owner, guest = "owner@example.org", "guest@example.org"
	deleted(t, s, owner, "work", "mine.ics", strings.Replace(event, "e1", "mine", 1))
	if err := s.PutShare(Share{Owner: owner, Collection: "work", To: guest, Write: true, Accepted: true}); err != nil {
		t.Fatal(err)
	}
	ref := Ref{Owner: owner, ID: "work"}
	for i := range 6 {
		name := "guest" + string(rune('a'+i)) + ".ics"
		if _, err := s.PutObject(ref, name, name, []byte(strings.Replace(event, "e1", name, 1)), nil, guest); err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveObject(ref, name, nil, guest); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := s.Trash(owner)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, e := range entries {
		if e.Name == "mine.ics" {
			kept = true
		}
	}
	if !kept {
		t.Errorf("the owner's own entry was evicted by the sharee's churn: %+v", entries)
	}
}

// Turning encryption on brings the trash under the account's own key with the collections.
func TestResealBringsTrashUnderTheAccountKey(t *testing.T) {
	s, ring := openRing(t)
	const owner = "owner@example.org"
	deleted(t, s, owner, "work", "e1.ics", event)
	own := bytes.Repeat([]byte{9}, seal.KeySize)
	release, err := ring.Hold(ring.Name(owner), own, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Reseal(owner); err != nil {
		t.Fatal(err)
	}
	if entries, err := s.Trash(owner); err != nil || len(entries) != 1 {
		t.Fatalf("held key: %d entries, %v", len(entries), err)
	}
	release()
	if entries, _ := s.Trash(owner); len(entries) != 0 {
		t.Errorf("a resealed entry still opens with no key at hand: %+v", entries)
	}
}

// A deleted collection is kept with its objects, and a restore brings both back where they were.
func TestADeletedCollectionComesBackWithItsObjects(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	h := s.Handler()
	home := HomePath(Calendar, owner) + "work/"
	if got := serve(t, h, owner, "MKCALENDAR", home, ""); got != http.StatusCreated {
		t.Fatalf("create: %d", got)
	}
	for _, name := range []string{"a.ics", "b.ics"} {
		r := httptest.NewRequest(http.MethodPut, home+name, strings.NewReader(strings.Replace(event, "e1", strings.TrimSuffix(name, ".ics"), 1)))
		r.Header.Set("Content-Type", "text/calendar")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(As(r.Context(), owner)))
		if w.Code != http.StatusCreated {
			t.Fatalf("put %s: %d", name, w.Code)
		}
	}
	if err := s.DeleteBy(Ref{Owner: owner, ID: "work"}, owner); err != nil {
		t.Fatal(err)
	}
	entries, err := s.Trash(owner)
	if err != nil {
		t.Fatal(err)
	}
	var whole *TrashEntry
	for i := range entries {
		if entries[i].Whole {
			whole = &entries[i]
		}
	}
	if whole == nil {
		t.Fatalf("the deleted collection is not in the trash: %+v", entries)
	}
	if whole.CollectionName != "work" || whole.Kind != Calendar || whole.Count != 2 {
		t.Errorf("entry = %+v, want the calendar with its two objects", whole)
	}
	if _, err := s.RestoreFromTrash(owner, whole.ID, owner, time.Now().UTC()); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c, err := s.Collection(Ref{Owner: owner, ID: "work"}); err != nil || c.Kind != Calendar {
		t.Fatalf("collection back = %+v, %v", c, err)
	}
	objects, err := s.Objects(Ref{Owner: owner, ID: "work"})
	if err != nil || len(objects) != 2 {
		t.Errorf("objects back = %d, %v", len(objects), err)
	}
	if left, _ := s.Trash(owner); len(left) != 0 {
		t.Errorf("trash still holds %+v", left)
	}
}

// A removed subscription waits in the trash as a collection, and restoring brings it back with its feed.
func TestARemovedFeedIsKept(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	c := Collection{ID: "feed", Owner: owner, Kind: Calendar, Name: "Feed", Feed: &Feed{URL: "https://example.org/c.ics"}}
	if _, err := s.Create(c); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(Ref{Owner: owner, ID: "feed"}); err != nil {
		t.Fatal(err)
	}
	entries, _ := s.Trash(owner)
	if len(entries) != 1 || !entries[0].Whole {
		t.Fatalf("a removed feed left %+v", entries)
	}
	if _, err := s.RestoreFromTrash(owner, entries[0].ID, owner, time.Now().UTC()); err != nil {
		t.Fatalf("restoring the feed: %v", err)
	}
	back, err := s.Collection(Ref{Owner: owner, ID: "feed"})
	if err != nil || back.Feed == nil {
		t.Fatalf("the restored subscription = %+v, %v", back, err)
	}
}

// With the trash turned off a delete is final; what was kept before stays until its window ends.
func TestTheAccountCanTurnTheTrashOff(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	deleted(t, s, owner, "work", "kept.ics", strings.Replace(event, "e1", "kept", 1))
	if err := s.SetNoTrash(owner, true); err != nil {
		t.Fatal(err)
	}
	if settings, err := s.Settings(owner); err != nil || !settings.NoTrash {
		t.Fatalf("settings = %+v, %v", settings, err)
	}
	deleted(t, s, owner, "work", "gone.ics", strings.Replace(event, "e1", "gone", 1))
	entries, err := s.Trash(owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name == "gone.ics" {
			t.Errorf("a delete with the trash off was kept: %+v", e)
		}
	}
	if len(entries) != 1 || entries[0].Name != "kept.ics" {
		t.Errorf("trash = %+v, want only the entry kept before it was turned off", entries)
	}
	if err := s.SetNoTrash(owner, false); err != nil {
		t.Fatal(err)
	}
	deleted(t, s, owner, "work", "again.ics", strings.Replace(event, "e1", "again", 1))
	if got, _ := s.Trash(owner); len(got) != 2 {
		t.Errorf("turning it back on kept nothing: %+v", got)
	}
}

// A collection deleted with the trash off leaves nothing behind either.
func TestATurnedOffTrashKeepsNoCollection(t *testing.T) {
	s := open(t)
	const owner = "owner@example.org"
	h := s.Handler()
	home := HomePath(Calendar, owner) + "work/"
	if got := serve(t, h, owner, "MKCALENDAR", home, ""); got != http.StatusCreated {
		t.Fatalf("create: %d", got)
	}
	if err := s.SetNoTrash(owner, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBy(Ref{Owner: owner, ID: "work"}, owner); err != nil {
		t.Fatal(err)
	}
	if entries, _ := s.Trash(owner); len(entries) != 0 {
		t.Errorf("a delete with the trash off was kept: %+v", entries)
	}
}

// The trash names a deleted object by what it says, not by the file it was saved under: a card names its
// contact, an event its summary, a journal its first line. A file named by an identifier says nothing, so
// the entry is left nameless for the page to say so.
func TestTrashNamesTheDeletedObject(t *testing.T) {
	const uidname = "78e95b7d-a73c-408a-aa17-e0ac818c695f"
	const nosummary = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:e2\r\n" +
		"DTSTAMP:20260101T100000Z\r\nDTSTART:20260102T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	cases := []struct {
		name, data, want string
	}{
		{"e1.ics", event, "Lunch"},
		{"ada.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c0\r\nFN:Ada Lovelace\r\nEND:VCARD\r\n", "Ada Lovelace"},
		{"named.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c1\r\nN:Lovelace;Ada;;;\r\nEND:VCARD\r\n", "Ada Lovelace"},
		{"reached.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:c2\r\nEMAIL:ada@example.org\r\nEND:VCARD\r\n", "ada@example.org"},
		{"j1.ics", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VJOURNAL\r\nUID:j1\r\n" +
			"DTSTAMP:20260101T100000Z\r\nDESCRIPTION:First line\\nsecond line\r\nEND:VJOURNAL\r\nEND:VCALENDAR\r\n", "First line"},
		// A file named by a word keeps it; one named by an identifier names nothing.
		{"lunch.ics", nosummary, "lunch"},
		{uidname + ".vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nEND:VCARD\r\n", ""},
		{uidname + ".ics", nosummary, ""},
	}
	for _, c := range cases {
		title, _ := objectTitle(&Object{Name: c.name, Data: []byte(c.data)})
		if title != c.want {
			t.Errorf("the name of %s = %q, want %q", c.name, title, c.want)
		}
	}

	// The title reaches the entry a delete leaves.
	s := open(t)
	const owner = "owner@example.org"
	deleted(t, s, owner, "work", "e1.ics", event)
	entries, err := s.Trash(owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("trash = %+v, want one entry", entries)
	}
	if entries[0].Title != "Lunch" {
		t.Errorf("the trash names the entry %q, want Lunch", entries[0].Title)
	}
}
