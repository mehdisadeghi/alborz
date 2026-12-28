# ADR 113: Local search index

Status: accepted. Amends ADR 12 (full-text index setting) and extends
ADR 51 (data-file keys) and ADR 65 (private data on disk).

## Context

Search today is entirely delegated to the upstream IMAP server
(ADR 12, ADR 69). Servers without a full-text plugin search only
headers, bodies and attachments are not searchable, and every query
waits on the server. The local data file (`alborz.db`, ADR 51) has a
flat key/value interface with ordered prefix scans and sealed values.

## Decision

### Storage and privacy

1. Package `internal/fts` implements `search.Index` over its own bbolt
   file, one per account and algorithm, at `<datadir>/index/<name>.bolt` with
   `name` the first 16 bytes of `sha256(hmac(loginKey, account+"|"+algo))` in
   hex. The index is therefore not in `alborz.db` (ADR 51), and a file name
   names neither an account nor an algorithm. Inside a file every key is a
   keyed hash from `seal.Names` and every value is sealed with
   `Root.Key("alborz.search")`; keys never name a folder or a term (ADR 70).
2. A request names the algorithm it is answered from, so two algorithms of one
   account keep two files side by side; an unnamed algorithm is
   `fts.DefaultAlgo`.
3. The index is a rebuildable cache: losing it costs a re-scan, never
   a message. A document is keyed by folder, UIDVALIDITY and UID; a folder
   whose UIDVALIDITY changes MUST start over, and `DeleteAccount` drops
   everything the account's file holds.
4. The stored text is capped at 32 KiB per message (`MaxBody`). Bodies
   and attachments are not copied into the index beyond that cap.

### Documents and terms

5. `search.Document` carries the account, folder, UIDVALIDITY, UID,
   date, size, Subject, From, To, Cc, Bcc, List-Id, an attachment flag
   and the extracted plain text of the message and its attachments.
6. Tokens are `search.Tokenize`: text is folded with `search.Fold`
   (case, Turkish i, Arabic/Persian yeh and kaf, `ß`), split on
   anything that is not a letter, number or combining mark (the
   Persian zero-width non-joiner separates words), and field values
   compare as whole folded tokens; a bare word also matches, through
   the folder's dictionary, any term containing it.
7. Postings are kept per account and folder per term, carrying UID and
   term frequencies per field (`all`, `from`, `to`, `cc`, `bcc`,
   `subject`, `list`, `body`). `has:attachment` is a synthetic term so
   it needs no folder scan. Ranking is BM25 over the folder's document
   count, average length and per-document length. Each folder also
   keeps a dictionary of its terms' text, so a bare word can match any
   term containing it. Quoted phrases and multi-word field values are
   verified as adjacent text in the stored document.

### Query handling

8. The index answers bare words, quoted phrases, `from:`, `to:`,
   `cc:`, `bcc:`, `subject:`, `list:`, `body:`, `text:`,
   `has:attachment`, `after:`, `before:`, `newer_than:`,
   `older_than:`, `larger:`, `smaller:`, `in:` and `-` negation.
9. Any other key or unreadable value MUST return
   `search.ErrUnsupportedQuery`; the caller then asks the upstream
   server rather than silently dropping the term. Search matches whole
   folded tokens and, through the folder's dictionary, substrings of
   them; the stored document text verifies the match.

## Consequences

- Folders that are indexed can be searched without waiting on the
  upstream SEARCH command; unindexed folders keep using the server.
- An index entry is only as current as the messages alborz has seen
  indexed; the server remains the source of truth.
- Index contents are unreadable without the login key, and an index file's
  name says nothing of its account or algorithm; the data file holds no index
  record at all.
- The mail layer backfills each folder in the background and records completion
  per UIDVALIDITY; a query answers from the local index only for a complete
  folder when the index supports its terms, otherwise the upstream server is
  asked as before. Messages fetched or opened before a backfill finishes are
  also indexed.

## References

- ADR 12, ADR 21, ADR 26, ADR 51, ADR 65, ADR 69, ADR 70
- RFC 9051 §6.4.4 (SEARCH), RFC 4551 (CONDSTORE)
- `search/index.go`, `search/tokenize.go`, `internal/fts/fts.go`
