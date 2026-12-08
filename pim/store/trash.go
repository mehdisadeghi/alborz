package store

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-vcard"

	"git.mehdix.org/alborz/internal/keyring"
	"git.mehdix.org/alborz/internal/kv"
)

// The room an account's trash may take (ADR 112). Nothing expires it: entries wait until the account
// empties the trash, and the room bounds what a share may add.
const (
	DefaultTrashBytes   = 20 << 20
	DefaultTrashEntries = 2000
	// trashGuestShare is the fraction of the room entries arriving through a share may take.
	trashGuestShare = 4
)

// trashInfo binds a trash wrap to its purpose, so a wrap cannot be moved to another one.
const trashInfo = Name + " trash"

// AccountSettings are the account's choices about its trash.
type AccountSettings struct {
	// NoTrash makes a delete final: nothing is kept, and what is kept already stays until its window ends.
	NoTrash bool
}

// Settings is the account's trash settings; one never set is the default, which keeps deletions.
func (s *Store) Settings(owner string) (AccountSettings, error) {
	var out AccountSettings
	err := s.db.View(func(tx kv.Tx) error {
		held, err := get[AccountSettings](tx, s.settingsKey(owner))
		if errors.Is(err, ErrNotFound) || held == nil {
			return nil
		}
		out = *held
		return err
	})
	return out, err
}

// SetNoTrash turns keeping deleted objects off or on: off makes a delete final at once.
func (s *Store) SetNoTrash(owner string, off bool) error {
	return s.db.Update(func(tx kv.Tx) error {
		return put(tx, s.settingsKey(owner), &AccountSettings{NoTrash: off})
	})
}

// TrashOff reports whether the account's deletes are final.
func (s *Store) TrashOff(owner string) (bool, error) {
	settings, err := s.Settings(owner)
	return settings.NoTrash, err
}

// SetTrashOff is SetNoTrash for the settings page.
func (s *Store) SetTrashOff(owner string, off bool) error { return s.SetNoTrash(owner, off) }

// trashOff is the account's choice, read in the delete's own transaction.
func (s *Store) trashOff(tx kv.Tx, owner string) bool {
	settings, err := get[AccountSettings](tx, s.settingsKey(owner))
	return err == nil && settings != nil && settings.NoTrash
}

// ErrTrashGone is a trash entry the window has already taken.
var ErrTrashGone = errors.New("store: the trash entry is gone")

// ErrNoCollection is a restore whose collection is gone and whose name another collection holds.
var ErrNoCollection = errors.New("store: a different collection holds the name")

// TrashEntry is a deleted object the owner may read, or a deleted collection with its objects.
type TrashEntry struct {
	ID string
	// Account owns the entry, and is who a restore writes as.
	Account string
	Name    string
	// Title is what the object says it is — a card's name, an event's summary — so the trash can name it
	// by that, not by the file it was saved under. Empty when the object says nothing.
	Title string
	UID   string
	ETag  string
	Size  int
	Guest bool
	// Whole says the entry holds a collection, and Count how many objects it holds.
	Whole bool
	Count int
	// DeletedAt is when the entry was made; DeletedBy is who made it.
	DeletedAt time.Time
	DeletedBy string
	// Collection is the collection the object belonged to, and the metadata a restore recreates it from.
	Collection     Ref
	CollectionName string
	Kind           Kind
	Color          string
	Components     []string
}

// trashPayload is what a trash entry seals: the object and the collection it belonged to, or a whole
// collection with its objects, and who deleted it.
type trashPayload struct {
	// Object is nil for an entry that holds a collection.
	Object     *Object `json:",omitempty"`
	Collection Collection
	// Objects are a collection entry's objects.
	Objects   []Object `json:",omitempty"`
	DeletedAt time.Time
	DeletedBy string
}

// trashRecord is the entry's plaintext: the sealed payload, and what caps and the sweep read without a key.
type trashRecord struct {
	// To is the payload sealed to the owner's key pair, where the account has one.
	To keyring.Wrap `json:",omitempty"`
	// Key is the payload under the instance's key, as an account without a pair keeps its collections.
	Key   []byte `json:",omitempty"`
	Guest bool   `json:",omitempty"`
	Size  int
}

// Trash is the owner's trash, newest first; entries a key at hand cannot open are not listed.
func (s *Store) Trash(owner string) ([]TrashEntry, error) {
	var out []TrashEntry
	err := s.db.View(func(tx kv.Tx) error {
		return keyed(tx).tx.Scan(s.trashOf(owner), func(k string, raw []byte) error {
			var rec trashRecord
			if json.Unmarshal(raw, &rec) != nil {
				return nil
			}
			p, err := s.openTrash(tx, owner, rec)
			if errors.Is(err, keyring.ErrLocked) || errors.Is(err, sealErr) {
				return nil
			}
			if err != nil {
				return nil
			}
			at, id := trashKeyParts(k)
			e := TrashEntry{
				ID: id, Account: owner, Size: rec.Size, Guest: rec.Guest, DeletedAt: at, DeletedBy: p.DeletedBy,
				Collection: p.Collection.Ref(), CollectionName: p.Collection.Name,
				Kind: p.Collection.Kind, Color: p.Collection.Color,
				Components: p.Collection.Components,
				Whole:      p.Object == nil, Count: len(p.Objects),
			}
			if p.Object != nil {
				e.Name, e.UID, e.ETag = p.Object.Name, p.Object.UID, p.Object.ETag
				// The section is the object's own, whatever else its collection holds.
				e.Title, e.Components = objectTitle(p.Object)
			}
			out = append(out, e)
			return nil
		})
	})
	slicesSortNewest(out)
	return out, err
}

// objectTitle names a deleted object by what it says, and names the iCalendar component it holds.
func objectTitle(o *Object) (string, []string) {
	switch strings.ToLower(path.Ext(o.Name)) {
	case ".vcf":
		card, err := vcard.NewDecoder(bytes.NewReader(o.Data)).Decode()
		if err != nil {
			return plainTitle(o.Name), nil
		}
		return saysTitle(cardTitle(card), o.Name), nil
	case ".ics":
		cal, err := ical.NewDecoder(bytes.NewReader(o.Data)).Decode()
		if err != nil {
			return plainTitle(o.Name), nil
		}
		return saysTitle(calendarTitle(cal), o.Name), componentsOf(cal)
	}
	return plainTitle(o.Name), nil
}

// cardTitle is the card's name: what it is called, then who to write to.
func cardTitle(card vcard.Card) string {
	if fn := card.PreferredValue(vcard.FieldFormattedName); fn != "" {
		return fn
	}
	if n := card.Name(); n != nil {
		var called []string
		for _, part := range []string{n.GivenName, n.AdditionalName, n.FamilyName} {
			if part != "" {
				called = append(called, part)
			}
		}
		if len(called) > 0 {
			return strings.Join(called, " ")
		}
	}
	for _, field := range []string{vcard.FieldNickname, vcard.FieldOrganization, vcard.FieldEmail, vcard.FieldTelephone} {
		if v := card.PreferredValue(field); v != "" {
			return v
		}
	}
	return ""
}

// calendarTitle is a component's summary, or the first line of a journal's text when it has no summary.
func calendarTitle(cal *ical.Calendar) string {
	for _, child := range cal.Children {
		switch child.Name {
		case ical.CompEvent, ical.CompToDo, ical.CompJournal:
			if summary, err := child.Props.Text(ical.PropSummary); err == nil && summary != "" {
				return summary
			}
			if child.Name == ical.CompJournal {
				if text, err := child.Props.Text(ical.PropDescription); err == nil && text != "" {
					return firstLine(text)
				}
			}
		}
	}
	return ""
}

// firstLine is the first line of a text, which a journal's description keeps as one long line.
func firstLine(text string) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return strings.TrimRight(text[:i], " \t\r")
	}
	return text
}

// saysTitle is what an object says it is, or its file's name when it says nothing.
func saysTitle(says, name string) string {
	if says != "" {
		return says
	}
	return plainTitle(name)
}

// plainTitle is a file's name without its extension, empty when the name is an identifier a machine
// made, which is nothing to read.
func plainTitle(name string) string {
	base := strings.TrimSuffix(name, path.Ext(name))
	if _, err := uuid.Parse(base); err == nil {
		return ""
	}
	// A restore renames an object with a short identifier: foo-a1b2c3.ics.
	if i := strings.LastIndexByte(base, '-'); i > 0 {
		if _, err := uuid.Parse(base[:i]); err == nil {
			return ""
		}
	}
	return base
}

// componentsOf names the iCalendar component a calendar holds, nil when it holds no calendar object.
func componentsOf(cal *ical.Calendar) []string {
	for _, child := range cal.Children {
		switch child.Name {
		case ical.CompEvent, ical.CompToDo, ical.CompJournal:
			return []string{child.Name}
		}
	}
	return nil
}

// ToTrash keeps o in its owner's trash, in the transaction of the delete that removes it. An object too
// large for the whole room, or one of a collection filled from a feed, is not kept.
func (s *Store) toTrash(tx kv.Tx, ref Ref, o *Object, by string, at time.Time) error {
	c, err := get[Collection](tx, s.collectionKey(ref))
	if err != nil {
		// The collection is gone: nothing is there to restore into.
		return nil
	}
	if c.Feed != nil {
		// Fetched objects come back from the feed.
		return nil
	}
	if s.trashOff(tx, ref.Owner) {
		// The account turned the trash off: a delete is final.
		return nil
	}
	plain, err := json.Marshal(trashPayload{Object: o, Collection: *c, DeletedAt: at, DeletedBy: by})
	if err != nil {
		return err
	}
	if len(plain) > s.trashRoom().bytes {
		return nil
	}
	rec := trashRecord{Size: len(plain), Guest: !strings.EqualFold(by, ref.Owner)}
	w, ok, err := s.ring.Wrap(s.ring.Name(ref.Owner), plain, trashInfo)
	if err != nil {
		return err
	}
	if ok {
		rec.To = w
	} else {
		rec.Key = keyed(tx).key.Seal(plain)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	// Written raw: the payload inside is already sealed to the owner, and the envelope is what the
	// sweep reads without a key.
	if err := keyed(tx).tx.Put(s.trashKey(ref.Owner, at, trashID()), raw); err != nil {
		return err
	}
	return s.enforceTrash(tx, ref.Owner)
}

// collectionToTrash keeps a deleted collection with its objects in its owner's trash, in the transaction
// of the delete that removes it; a removed subscription comes back with its feed.
func (s *Store) collectionToTrash(tx kv.Tx, c Collection, by string, at time.Time) error {
	if s.trashOff(tx, c.Owner) {
		return nil
	}
	var objects []Object
	if err := each(tx, s.objectsOf(c.Ref()), func(o Object) error {
		objects = append(objects, o)
		return nil
	}); err != nil {
		return err
	}
	plain, err := json.Marshal(trashPayload{Collection: c, Objects: objects, DeletedAt: at, DeletedBy: by})
	if err != nil {
		return err
	}
	if len(plain) > s.trashRoom().bytes {
		return nil
	}
	rec := trashRecord{Size: len(plain), Guest: !strings.EqualFold(by, c.Owner)}
	w, ok, err := s.ring.Wrap(s.ring.Name(c.Owner), plain, trashInfo)
	if err != nil {
		return err
	}
	if ok {
		rec.To = w
	} else {
		rec.Key = keyed(tx).key.Seal(plain)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := keyed(tx).tx.Put(s.trashKey(c.Owner, at, trashID()), raw); err != nil {
		return err
	}
	return s.enforceTrash(tx, c.Owner)
}

// EmptyTrash drops every entry the owner has, and returns how many went.
func (s *Store) EmptyTrash(owner string) (int, error) {
	gone := 0
	err := s.db.Update(func(tx kv.Tx) error {
		var keys []string
		if err := keyed(tx).tx.Scan(s.trashOf(owner), func(k string, _ []byte) error {
			keys = append(keys, k)
			return nil
		}); err != nil {
			return err
		}
		for _, k := range keys {
			if err := tx.Delete(k); err != nil {
				return err
			}
			gone++
		}
		return nil
	})
	return gone, err
}

// DeleteFromTrash drops one entry at once.
func (s *Store) DeleteFromTrash(owner, id string) error {
	return s.db.Update(func(tx kv.Tx) error {
		k, _, err := s.findTrash(tx, owner, id)
		if err != nil {
			return err
		}
		return tx.Delete(k)
	})
}

// RestoreFromTrash puts an entry back in its collection, recreating the collection from the entry when the
// collection is gone, and returns the object it made.
func (s *Store) RestoreFromTrash(owner, id string, by string, now time.Time) (*Object, error) {
	owner = strings.ToLower(owner)
	// The entry's collection is known before the write, so the accounts that see it hear of the change.
	var ref Ref
	if err := s.db.View(func(tx kv.Tx) error {
		_, rec, err := s.findTrash(tx, owner, id)
		if err != nil {
			return err
		}
		p, err := s.openTrash(tx, owner, rec)
		if err != nil {
			return err
		}
		ref = p.Collection.Ref()
		return nil
	}); err != nil {
		return nil, storeError(err)
	}
	var made *Object
	err := s.change(ref, func(tx kv.Tx) error {
		k, rec, err := s.findTrash(tx, owner, id)
		if err != nil {
			return err
		}
		p, err := s.openTrash(tx, owner, rec)
		if err != nil {
			return err
		}
		if made, err = s.restorePayload(tx, owner, id, p, by, now); err != nil {
			return err
		}
		return tx.Delete(k)
	})
	if err != nil {
		return nil, storeError(err)
	}
	return made, nil
}

// restorePayload puts an entry back: its object in its collection, or a whole collection with its objects.
func (s *Store) restorePayload(tx kv.Tx, owner, id string, p trashPayload, by string, now time.Time) (*Object, error) {
	ref, err := s.restoreCollection(tx, owner, p.Collection)
	if err != nil {
		return nil, err
	}
	if p.Object != nil {
		name, err := s.restoreName(tx, ref, p.Object.Name, id, p.Object.UID)
		if err != nil {
			return nil, err
		}
		return s.putObject(tx, ref, name, p.Object.UID, p.Object.Data, nil, by, now)
	}
	var first *Object
	for i := range p.Objects {
		o := &p.Objects[i]
		name, err := s.restoreName(tx, ref, o.Name, id, o.UID)
		if err != nil {
			return nil, err
		}
		made, err := s.putObject(tx, ref, name, o.UID, o.Data, nil, by, now)
		if err != nil {
			return nil, err
		}
		if first == nil {
			first = made
		}
	}
	return first, nil
}

// restoreCollection is the collection an entry goes back to: the one it was deleted from, or one made
// again from the entry's metadata. A collection of the same name that is another collection is refused.
func (s *Store) restoreCollection(tx kv.Tx, owner string, was Collection) (Ref, error) {
	ref := Ref{Owner: owner, ID: was.ID}
	if tx.Get(s.collectionKey(ref)) != nil {
		return ref, nil
	}
	// The identifier it had, if no collection of the owner's holds it.
	var taken bool
	if err := each(tx, s.collectionsOf(owner), func(c Collection) error {
		if c.ID == was.ID || strings.EqualFold(c.Name, was.Name) {
			taken = true
		}
		return nil
	}); err != nil {
		return Ref{}, err
	}
	if taken {
		return Ref{}, ErrNoCollection
	}
	c := was
	c.Owner, c.ID = owner, was.ID
	// Back as it was, but for a public address, which a delete withdraws for good.
	c.Public, c.Made = "", 0
	if _, err := s.createCollection(tx, c); err != nil {
		return Ref{}, err
	}
	return ref, nil
}

// restoreName is the name an object goes back under: its own, or one that keeps its extension.
func (s *Store) restoreName(tx kv.Tx, ref Ref, name, id, uid string) (string, error) {
	if holder, err := get[Object](tx, s.objectKey(ref, name)); err == nil && holder != nil {
		if uid != "" && holder.UID == uid {
			return "", ErrUIDConflict
		}
		name = withID(name, id)
	}
	if uid != "" {
		if raw := tx.Get(s.uidKey(ref, uid)); raw != nil && string(raw) != name {
			return "", ErrUIDConflict
		}
	}
	return name, nil
}

// withID puts a short identifier before a name's extension: foo.ics becomes foo-a1b2c3.ics.
func withID(name, id string) string {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	short := id
	if len(short) > 6 {
		short = short[:6]
	}
	if base == "" {
		base = "restored"
	}
	return base + "-" + short + ext
}

// enforceTrash evicts the owner's oldest entries until the room is kept: entries through a share may take
// only their part, so churn through a share cannot evict the owner's own.
func (s *Store) enforceTrash(tx kv.Tx, owner string) error {
	type entry struct {
		key   string
		size  int
		guest bool
	}
	var all []entry
	if err := keyed(tx).tx.Scan(s.trashOf(owner), func(k string, raw []byte) error {
		var rec trashRecord
		if json.Unmarshal(raw, &rec) != nil {
			return nil
		}
		all = append(all, entry{key: k, size: rec.Size, guest: rec.Guest})
		return nil
	}); err != nil {
		return err
	}
	var bytes, entries, guestBytes, guestEntries int
	for _, e := range all {
		bytes += e.size
		entries++
		if e.guest {
			guestBytes += e.size
			guestEntries++
		}
	}
	room := s.trashRoom()
	over := func() bool {
		return bytes > room.bytes || entries > room.entries ||
			guestBytes > room.bytes/trashGuestShare || guestEntries > room.entries/trashGuestShare
	}
	// Keys sort by deletion time, so the first of a bucket is its oldest.
	for _, e := range all {
		if !over() {
			break
		}
		guestOver := guestBytes > room.bytes/trashGuestShare || guestEntries > room.entries/trashGuestShare
		if guestOver && !e.guest {
			continue
		}
		if err := tx.Delete(e.key); err != nil {
			return err
		}
		bytes, entries = bytes-e.size, entries-1
		if e.guest {
			guestBytes, guestEntries = guestBytes-e.size, guestEntries-1
		}
	}
	return nil
}

// SetTrashLimit sets the room an account's trash may take; a zero keeps the default.
func (s *Store) SetTrashLimit(bytes, entries int) {
	if bytes > 0 {
		s.trashBytes = bytes
	}
	if entries > 0 {
		s.trashEntries = entries
	}
}

func (s *Store) trashRoom() struct{ bytes, entries int } {
	room := struct{ bytes, entries int }{s.trashBytes, s.trashEntries}
	if room.bytes == 0 {
		room.bytes = DefaultTrashBytes
	}
	if room.entries == 0 {
		room.entries = DefaultTrashEntries
	}
	return room
}

// findTrash is the entry with id, by the identifier its key ends with.
func (s *Store) findTrash(tx kv.Tx, owner, id string) (string, trashRecord, error) {
	var (
		found string
		rec   trashRecord
	)
	err := keyed(tx).tx.Scan(s.trashOf(owner), func(k string, raw []byte) error {
		if _, at := trashKeyParts(k); at == id {
			found = k
			return json.Unmarshal(raw, &rec)
		}
		return nil
	})
	if err != nil {
		return "", rec, err
	}
	if found == "" {
		return "", rec, ErrTrashGone
	}
	return found, rec, nil
}

// openTrash opens an entry's payload: under the owner's pair, else under the instance's key.
func (s *Store) openTrash(tx kv.Tx, owner string, rec trashRecord) (trashPayload, error) {
	var p trashPayload
	var plain []byte
	switch {
	case rec.To.Key != nil:
		opened, ok := s.ring.Unwrap(map[string]keyring.Wrap{s.ring.Name(owner): rec.To}, trashInfo)
		if !ok {
			return p, keyring.ErrLocked
		}
		plain = opened
	case rec.Key != nil:
		opened, err := keyed(tx).key.Open(rec.Key)
		if err != nil {
			return p, sealErr
		}
		plain = opened
	default:
		return p, ErrTrashGone
	}
	err := json.Unmarshal(plain, &p)
	return p, err
}

// trashKeyParts reads an entry key's deletion time and identifier.
func trashKeyParts(k string) (time.Time, string) {
	at := k[strings.LastIndexByte(k, '/')+1:]
	ts, rest, ok := strings.Cut(at, "-")
	if !ok {
		return time.Time{}, at
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return time.Time{}, at
	}
	return time.Unix(0, n).UTC(), rest
}

// trashID names an entry: eight random bytes, hexadecimal.
func trashID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// sealErr is a payload the instance's key does not open: a leftover of a reset, not an error to report.
var sealErr = errors.New("store: the trash entry does not open")

func slicesSortNewest(entries []TrashEntry) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].DeletedAt.After(entries[j].DeletedAt) })
}
