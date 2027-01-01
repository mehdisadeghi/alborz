# ADR 114: Pin-aware mail order

Status: accepted. Amends ADR 61.

## Context

The `$Pinned` keyword moves pinned messages ahead of older mail. Folder pages and message neighbours must use the same order, while an unpinned folder retains its sequence-order fast path.

## Decision

1. When a folder has pinned messages, its pages and neighbours MUST partition one arrival-ordered UID list into pinned and unpinned halves, preserving each half's order.
2. Sorted, searched, and filtered held orders MUST include the same pin partition before the order is cached.
3. Without pinned messages, the folder's own pages and neighbours MUST keep the existing sequence-order and ESEARCH fast path.

## Consequences

- A folder with pins needs a full UID order instead of the sequence-range fast path.
- Servers that reject the `$Pinned` search leave the existing order unchanged.
- Pin changes invalidate held orders through the existing flag-change path.

## References

- ADR 61
- `mail/imap.go` (`folderOrder`, `folderNeighbors`, `listMessages`, `pinFirstUIDs`)
- `mail/listing.go` (`fetchRows`, `unifiedLess`)
- `mail/place.go` (`placeInList`)
