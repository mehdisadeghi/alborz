# ADR 112: A trash for deleted DAV objects

Status: accepted.

## Context

Deleting a calendar object or a contact is one DELETE away, and a client that syncs wrongly
can delete dozens at once. Nothing kept is recoverable: `RemoveObject` removes the object and
its UID index in one transaction, and the collection's key goes with the collection. An account
needs a place in which the reader can put a deleted object back.

## Decision

1. A deleted object MUST be kept in the owner's trash until the account empties the trash, with
   its bytes, ETag, UID, collection identity, deletion time and who deleted it. Nothing MUST
   expire an entry on its own: only the account's own emptying removes it.
2. Trash entries MUST be sealed to the owning account alone, write-only for everyone else:
   any credential able to write the collection (a sharee, a collection-scoped or read-only
   device password, a background job) MUST be able to deposit an entry, and only the account's
   own key (a full login or an unscoped device password) MUST open it.
3. The plaintext of a trash entry MUST hold only what the room and the listing need: its
   deletion time in the key order, its size, and whether it came through a share. The object
   bytes, the UID, `deleted by` and the collection's metadata MUST be sealed.
4. Caps MUST be enforced in the same transaction as the write that adds the entry: at most
   `TrashMaxBytes` and `TrashMaxEntries` per account, of which entries arriving through a share
   occupy at most a quarter, so churn through a share MUST NOT evict the owner's own entries.
   An object larger than `TrashMaxBytes` MUST NOT be trashed.
5. A restore MUST put the object back in its collection by collection ID: the collection it
   belongs to, else the collection recreated from the entry's metadata, else a refusal when a
   different collection now holds the name. A name conflict MUST keep the file extension
   (`foo.ics` becomes `foo-<id>.ics`). A UID held by another object MUST refuse the restore
   rather than break the UID index.
6. A restore MUST advance the object's modification time, its collection's CTag and the
   global CTag counter, and MUST keep the ETag: an ETag is a hash of the bytes, and identical
   bytes are the same object.
7. Deleting a collection MUST keep the collection, its name, kind, colour, components and its
   objects in the trash as one entry, and a restore MUST bring the collection and its objects
   back at the address they had. This holds for collections alborz keeps itself: a collection on
   a server the account named is deleted there and is that server's to keep, so alborz neither
   keeps nor restores it.
   Objects already in the trash when their collection is deleted MUST stay as their own entries.
8. Trash MUST NOT be exported with the account's archive, and MUST NOT be a DAV collection:
   no client browses it.
9. The account MUST be able to turn the trash off, kept with its collections and read in the
    delete's own transaction, so a delete through a page or a client is final at once. Turning
    it off MUST NOT drop what is already kept: those entries stay until the account empties them.

## Consequences

- Bytes of a deleted object stay in the data file until the reader empties the trash, so a
  trash nobody empties keeps growing up to its room; the room is what bounds it.
- An account whose encryption is off seals its trash under the instance key, as its
  collections are; turning encryption on reseals trash with the rest (ADR 51, ADR 72).
- A DELETE through a share places an entry in the owner's trash, and the sharee cannot read it.
- Deleting a calendar or an address book is undoable while its entry is in the trash; the entry
  holds the whole collection, so a large collection may pass the room and be deleted for good.
- A collection on a server the account named is not kept: what happens there is that server's.
- An account whose trash is off loses a deleted object at once; a delete cannot be undone there.

## References

- RFC 4791, RFC 6352
- ADR 51, ADR 72, ADR 109
- `pim/store/trash.go`, `pim/store/store.go` (`RemoveObject`, `PutObject`, `Create`),
  `internal/keyring/keyring.go` (`Wrap`, `Unwrap`), `pim/web/owndav.go` (`Mount`)
