// Package fts is the sealed, per-account full-text search index (ADR 113).
//
// One bbolt file holds one account's index under one algorithm, at
// <datadir>/index/<name>.bolt with name the hash of the pair keyed by the
// instance login key, so a file name names neither an account nor an algorithm
// and the index never shares alborz.db. Inside a file every key is a keyed hash
// of what it names and every value is sealed under the instance key derived for
// search, satisfying ADR 65 and ADR 70.
package fts

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"git.mehdix.org/alborz/internal/kv"
	"git.mehdix.org/alborz/internal/kv/bolt"
	"git.mehdix.org/alborz/internal/seal"
	"git.mehdix.org/alborz/search"
)

const (
	// DefaultAlgo is the algorithm an index is built under when a caller names none.
	DefaultAlgo = "v1"
	// MaxBody caps the extracted message text kept per document.
	MaxBody = 32 << 10
	// indexSchema bumps when stored index records change shape; older folders reindex.
	indexSchema = 2
	// openTimeout bounds the wait for an index file's lock.
	openTimeout = 5 * time.Second
)

// ValidAlgo says whether algo is a name a request may ask for: short, and made
// of characters that survive a URL and a file name.
func ValidAlgo(algo string) bool {
	if algo == "" || len(algo) > 16 {
		return false
	}
	for i := 0; i < len(algo); i++ {
		c := algo[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// FileName is the index file's name for account under algo: the first 16 bytes
// of the hash of the pair keyed by the login key, so the name leaks nothing.
func FileName(root seal.Root, account, algo string) string {
	sum := sha256.Sum256(root.MAC(account + "|" + algo))
	return hex.EncodeToString(sum[:16]) + ".bolt"
}

var errCorrupt = errors.New("fts: corrupt index record")

// Field slots in a posting entry.
const (
	fAll = iota
	fFrom
	fTo
	fCC
	fBCC
	fSubject
	fList
	fBody
	nFields
)

// attachTerm is a synthetic token present only in documents with an attachment,
// so has:attachment is answered from postings rather than a folder scan.
const attachTerm = "\x00has:attachment"

type counts [nFields]uint32

type storedDoc struct {
	Folder        string `json:"f"`
	Validity      uint32 `json:"v"`
	UID           uint32 `json:"u"`
	Date          int64  `json:"d"`
	Size          int64  `json:"s"`
	Subject       string `json:"su,omitempty"`
	From          string `json:"fr,omitempty"`
	To            string `json:"to,omitempty"`
	Cc            string `json:"cc,omitempty"`
	Bcc           string `json:"bc,omitempty"`
	ListID        string `json:"li,omitempty"`
	HasAttachment bool   `json:"ha,omitempty"`
	Body          string `json:"b,omitempty"`
	Length        int    `json:"l"`
}

type folderStat struct {
	Folder   string `json:"f"`
	Validity uint32 `json:"v"`
	Docs     int    `json:"n"`
	TotalLen int64  `json:"l"`
	UIDNext  uint32 `json:"un,omitempty"`
	// Complete says every message in the folder up to UIDNext was indexed.
	Complete bool `json:"c,omitempty"`
	Schema   int  `json:"sv,omitempty"`
	// Cursor is the next UID to index while a full build is in progress.
	Cursor uint32 `json:"cur,omitempty"`
}

// Index is one account's index under one algorithm, in its own file.
type Index struct {
	db    kv.DB
	acct  string
	key   *seal.Key
	names seal.Names
}

// Open opens the index file for account under algo in dir, creating it and its
// directory; two algorithms of one account are two files. A file already open in
// this process is returned again, since one bbolt file takes one handle.
func Open(dir string, root seal.Root, account, algo string) (*Index, error) {
	if algo == "" {
		algo = DefaultAlgo
	}
	path := filepath.Join(dir, "index", FileName(root, account, algo))
	// Hold openMu across open+register: a check-then-open race would hand
	// out two handles for one bbolt file.
	openMu.Lock()
	defer openMu.Unlock()
	if ix := openFiles[path]; ix != nil {
		return ix, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, openTimeout)
	if err != nil {
		return nil, err
	}
	ix := &Index{db: db, acct: strings.ToLower(account), key: root.Key("alborz.search"), names: root.Names()}
	if openFiles == nil {
		openFiles = map[string]*Index{}
	}
	openFiles[path] = ix
	return ix, nil
}

// openFiles are the index files this process holds, by path.
var (
	openMu    sync.Mutex
	openFiles map[string]*Index
)

// Close releases the index file. A second Close is a no-op.
func (ix *Index) Close() error {
	openMu.Lock()
	found := false
	for path, held := range openFiles {
		if held == ix {
			delete(openFiles, path)
			found = true
			break
		}
	}
	openMu.Unlock()
	if !found {
		return nil
	}
	return ix.db.Close()
}

func (ix *Index) folderHash(folder string) string {
	return ix.names.Of("folder\x00" + ix.acct + "\x00" + folder)
}

func (ix *Index) termHash(term string) string {
	return ix.names.Of("term\x00" + ix.acct + "\x00" + term)
}

func (ix *Index) statKey(folderHash string) string { return "stat/" + folderHash }

func (ix *Index) docKey(folderHash string, validity, uid uint32) string {
	return "doc/" + folderHash + "/" +
		strconv.FormatUint(uint64(validity), 10) + "/" + strconv.FormatUint(uint64(uid), 10)
}

func (ix *Index) docPrefix(folderHash string) string { return "doc/" + folderHash + "/" }

func (ix *Index) termKey(folderHash, term string) string {
	return ix.termKeyByHash(folderHash, ix.termHash(term))
}

func (ix *Index) termKeyByHash(folderHash, hash string) string {
	return "term/" + folderHash + "/" + hash
}

func (ix *Index) termPrefix(folderHash string) string { return "term/" + folderHash + "/" }

func (ix *Index) dictKey(folderHash, term string) string {
	return "dict/" + folderHash + "/" + ix.termHash(term)
}

func (ix *Index) dictPrefix(folderHash string) string { return "dict/" + folderHash + "/" }

func clamp(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	for i := range s {
		if i >= maxLen {
			return s[:i]
		}
	}
	return s
}

// IndexMessage adds or replaces one document.
func (ix *Index) IndexMessage(ctx context.Context, doc search.Document) error {
	return ix.IndexMessages(ctx, []search.Document{doc})
}

// IndexMessages adds or replaces documents in one transaction.
func (ix *Index) IndexMessages(ctx context.Context, docs []search.Document) error {
	if len(docs) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, d := range docs {
		if d.Account == "" || d.Folder == "" {
			return errors.New("fts: a document needs an account and a folder")
		}
	}
	return ix.db.Update(func(tx kv.Tx) error {
		// A folder whose UIDVALIDITY changed starts over: old UIDs cannot name
		// the same messages any more.
		type folderID struct{ folder string }
		checked := map[folderID]uint32{}
		for _, d := range docs {
			id := folderID{ix.folderHash(d.Folder)}
			if v, ok := checked[id]; ok {
				if v != d.UIDValidity {
					return errors.New("fts: one batch names two UIDVALIDITYs of a folder")
				}
				continue
			}
			checked[id] = d.UIDValidity
			st, err := ix.loadStat(tx, ix.statKey(id.folder))
			if err != nil {
				return err
			}
			if st != nil && st.Validity != 0 && st.Validity != d.UIDValidity {
				if err := ix.forgetFolderTx(tx, id.folder); err != nil {
					return err
				}
			}
		}

		// posting key -> term metadata and uid -> new counts (nil removes the uid)
		type termChange struct {
			folderHash, term, key string
			entries               map[uint32]*counts
		}
		changes := map[string]*termChange{}
		delta := func(folderHash, term string, uid uint32, c *counts) {
			key := ix.termKey(folderHash, term)
			ch := changes[key]
			if ch == nil {
				ch = &termChange{folderHash: folderHash, term: term, key: key, entries: map[uint32]*counts{}}
				changes[key] = ch
			}
			ch.entries[uid] = c
		}
		stats := map[string]*folderStat{}
		statOf := func(folderHash, folder string, validity uint32) (*folderStat, error) {
			key := ix.statKey(folderHash)
			if st := stats[key]; st != nil {
				return st, nil
			}
			st, err := ix.loadStat(tx, key)
			if err != nil {
				return nil, err
			}
			if st == nil {
				st = &folderStat{Folder: folder, Validity: validity, Schema: indexSchema}
			}
			if st.Validity != validity {
				st.Validity = validity
			}
			stats[key] = st
			return st, nil
		}

		for _, d := range docs {
			folderHash := ix.folderHash(d.Folder)
			dk := ix.docKey(folderHash, d.UIDValidity, d.UID)
			st, err := statOf(folderHash, d.Folder, d.UIDValidity)
			if err != nil {
				return err
			}
			if oldRaw := tx.Get(dk); oldRaw != nil {
				var old storedDoc
				plain, err := ix.key.Open(oldRaw)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(plain, &old); err != nil {
					return fmt.Errorf("%w: %v", errCorrupt, err)
				}
				oldTokens, _ := documentTokens(old)
				for term := range oldTokens {
					delta(folderHash, term, old.UID, nil)
				}
				if d.Append {
					// A re-indexed part is the stored suffix; a part that
					// merely occurs inside the body is a distinct part.
					if strings.HasSuffix(old.Body, d.Body) {
						d.Body = old.Body
					} else {
						d.Body = old.Body + " " + d.Body
					}
				}
				st.Docs--
				st.TotalLen -= int64(old.Length)
			}

			doc := storedDoc{
				Folder: d.Folder, Validity: d.UIDValidity, UID: d.UID,
				Date: unixOrZero(d.Date), Size: d.Size,
				Subject: d.Subject, From: d.From, To: d.To, Cc: d.Cc, Bcc: d.Bcc,
				ListID: d.ListID, HasAttachment: d.HasAttachment, Body: clamp(d.Body, MaxBody),
			}
			tokens, length := documentTokens(doc)
			doc.Length = length
			raw, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			if err := tx.Put(dk, ix.key.Seal(raw)); err != nil {
				return err
			}
			for term, c := range tokens {
				delta(folderHash, term, d.UID, c)
			}
			st.Docs++
			st.TotalLen += int64(length)
		}

		for _, ch := range changes {
			existedBefore := false
			var entries map[uint32]*counts
			if raw := tx.Get(ch.key); raw != nil {
				existedBefore = true
				plain, err := ix.key.Open(raw)
				if err != nil {
					return err
				}
				entries, err = decodePosting(plain)
				if err != nil {
					return err
				}
			}
			if entries == nil {
				entries = map[uint32]*counts{}
			}
			for uid, c := range ch.entries {
				if c == nil {
					delete(entries, uid)
				} else {
					entries[uid] = c
				}
			}
			existsAfter := len(entries) > 0
			if !existsAfter {
				if err := tx.Delete(ch.key); err != nil {
					return err
				}
			} else if err := tx.Put(ch.key, ix.key.Seal(encodePosting(entries))); err != nil {
				return err
			}
			if ch.term == attachTerm || existedBefore == existsAfter {
				continue
			}
			dictKey := ix.dictKey(ch.folderHash, ch.term)
			if existsAfter {
				if err := tx.Put(dictKey, ix.key.Seal([]byte(ch.term))); err != nil {
					return err
				}
			} else if err := tx.Delete(dictKey); err != nil {
				return err
			}
		}

		for key, st := range stats {
			if st.Docs <= 0 && !st.Complete {
				if err := tx.Delete(key); err != nil {
					return err
				}
				continue
			}
			raw, err := json.Marshal(st)
			if err != nil {
				return err
			}
			if err := tx.Put(key, ix.key.Seal(raw)); err != nil {
				return err
			}
		}
		return nil
	})
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func (ix *Index) loadStat(tx kv.Tx, key string) (*folderStat, error) {
	raw := tx.Get(key)
	if raw == nil {
		return nil, nil
	}
	plain, err := ix.key.Open(raw)
	if err != nil {
		return nil, err
	}
	var st folderStat
	if err := json.Unmarshal(plain, &st); err != nil {
		return nil, fmt.Errorf("%w: %v", errCorrupt, err)
	}
	return &st, nil
}

// ForgetFolder drops a folder's index; the caller uses it when the folder's
// UIDVALIDITY changes or the folder is deleted.
func (ix *Index) ForgetFolder(ctx context.Context, _ string, folder string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ix.db.Update(func(tx kv.Tx) error {
		return ix.forgetFolderTx(tx, ix.folderHash(folder))
	})
}

func (ix *Index) forgetFolderTx(tx kv.Tx, folderHash string) error {
	if err := kv.DeleteUnder(tx, ix.docPrefix(folderHash), nil); err != nil {
		return err
	}
	if err := kv.DeleteUnder(tx, ix.termPrefix(folderHash), nil); err != nil {
		return err
	}
	if err := kv.DeleteUnder(tx, ix.dictPrefix(folderHash), nil); err != nil {
		return err
	}
	return tx.Delete(ix.statKey(folderHash))
}

// FolderProgress is what the index knows of a folder: the UIDVALIDITY it was
// built under, the UIDNEXT it reached, and whether every message up to that
// UID was indexed.
type FolderProgress struct {
	Validity uint32
	UIDNext  uint32
	Docs     int
	Cursor   uint32
	Complete bool
	// Current says the folder was indexed by the current index schema.
	Current bool
}

func (ix *Index) FolderProgress(ctx context.Context, _ string, folder string) (FolderProgress, error) {
	if err := ctx.Err(); err != nil {
		return FolderProgress{}, err
	}
	key := ix.statKey(ix.folderHash(folder))
	var p FolderProgress
	err := ix.db.View(func(tx kv.Tx) error {
		st, err := ix.loadStat(tx, key)
		if err != nil || st == nil {
			return err
		}
		p = FolderProgress{Validity: st.Validity, UIDNext: st.UIDNext, Docs: st.Docs, Cursor: st.Cursor, Complete: st.Complete, Current: st.Schema == indexSchema}
		return nil
	})
	return p, err
}

// FolderState reports the folder's UIDVALIDITY and whether it is complete.
func (ix *Index) FolderState(ctx context.Context, account, folder string) (validity uint32, complete bool, err error) {
	p, err := ix.FolderProgress(ctx, account, folder)
	return p.Validity, p.Complete, err
}

// MarkComplete records that the folder was fully indexed under validity, up to uidNext.
func (ix *Index) MarkComplete(ctx context.Context, _ string, folder string, validity, uidNext uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	folderHash := ix.folderHash(folder)
	return ix.db.Update(func(tx kv.Tx) error {
		key := ix.statKey(folderHash)
		st, err := ix.loadStat(tx, key)
		if err != nil {
			return err
		}
		if st == nil {
			st = &folderStat{Folder: folder, Validity: validity}
		} else if st.Validity != validity {
			if err := ix.forgetFolderTx(tx, folderHash); err != nil {
				return err
			}
			st = &folderStat{Folder: folder, Validity: validity}
		}
		st.Complete = true
		st.UIDNext = uidNext
		st.Schema = indexSchema
		st.Cursor = 0
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.Put(key, ix.key.Seal(raw))
	})
}

// DeleteAccount drops everything the index holds for its account.
func (ix *Index) DeleteAccount(ctx context.Context, account string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.ToLower(account) != ix.acct {
		return nil
	}
	return ix.db.Update(func(tx kv.Tx) error {
		for _, prefix := range []string{"doc/", "term/", "dict/", "stat/"} {
			if err := kv.DeleteUnder(tx, prefix, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

func documentTokens(doc storedDoc) (map[string]*counts, int) {
	fields := []struct {
		idx  int
		text string
	}{
		{fFrom, doc.From},
		{fTo, doc.To},
		{fCC, doc.Cc},
		{fBCC, doc.Bcc},
		{fSubject, doc.Subject},
		{fList, doc.ListID},
		{fBody, doc.Body},
	}
	m := map[string]*counts{}
	total := 0
	add := func(term string, field int, n uint32) {
		c := m[term]
		if c == nil {
			c = &counts{}
			m[term] = c
		}
		c[field] += n
		c[fAll] += n
	}
	for _, f := range fields {
		for _, tok := range search.Tokenize(f.text) {
			add(tok, f.idx, 1)
			total++
		}
	}
	if doc.HasAttachment {
		add(attachTerm, fAll, 1)
	}
	return m, total
}

func encodePosting(entries map[uint32]*counts) []byte {
	uids := make([]uint32, 0, len(entries))
	for uid := range entries {
		uids = append(uids, uid)
	}
	slices.Sort(uids)
	var b []byte
	for _, uid := range uids {
		b = binary.AppendUvarint(b, uint64(uid))
		c := entries[uid]
		for i := range nFields {
			b = binary.AppendUvarint(b, uint64(c[i]))
		}
	}
	return b
}

func decodePosting(raw []byte) (map[uint32]*counts, error) {
	out := map[uint32]*counts{}
	const maxUID = uint64(^uint32(0))
	const maxUint32 = uint64(1<<32 - 1)
	for len(raw) > 0 {
		uid, n := binary.Uvarint(raw)
		if n <= 0 || uid == 0 || uid > maxUID {
			return nil, errCorrupt
		}
		raw = raw[n:]
		c := &counts{}
		for i := range nFields {
			v, n := binary.Uvarint(raw)
			if n <= 0 || v > maxUint32 {
				return nil, errCorrupt
			}
			raw = raw[n:]
			c[i] = uint32(v)
		}
		out[uint32(uid)] = c
	}
	return out, nil
}

var fieldKeys = map[string]int{
	"": fAll, "from": fFrom, "to": fTo, "cc": fCC, "bcc": fBCC,
	"subject": fSubject, "list": fList, "body": fBody, "text": fAll,
}

type textCond struct {
	field     int
	tokens    []string
	phrase    string
	not       bool
	substring bool
}

type metaCond struct {
	kind string
	day  time.Time
	size int64
	not  bool
}

type plan struct {
	texts   []textCond
	meta    []metaCond
	in      string
	exclude []string
}

var queryDayLayouts = []string{"2006-01-02", "2006/01/02"}

func (ix *Index) parsePlan(q search.Query, now time.Time) (*plan, error) {
	p := &plan{}
	for _, term := range q {
		key := strings.ToLower(term.Key)
		if key == "in" {
			value := strings.ToLower(term.Value)
			if term.Not {
				p.exclude = append(p.exclude, term.Value)
			} else if value == "anywhere" || value == "all" {
				p.in = ""
			} else {
				p.in = term.Value
			}
			continue
		}
		if key == "has" {
			switch strings.ToLower(term.Value) {
			case "attachment", "attachments":
				p.texts = append(p.texts, textCond{field: fAll, tokens: []string{attachTerm}, not: term.Not})
			default:
				return nil, search.ErrUnsupportedQuery
			}
			continue
		}
		if field, ok := fieldKeys[key]; ok {
			value := strings.ReplaceAll(term.Value, "*", "")
			toks := search.Tokenize(value)
			if len(toks) == 0 {
				return nil, search.ErrUnsupportedQuery
			}
			// Bare unquoted words match substrings (ADR 113 rule 6), like
			// upstream TEXT; quoted phrases and field values stay whole.
			tc := textCond{field: field, tokens: toks, not: term.Not, substring: strings.Contains(term.Value, "*") || key == "" && !term.Quoted}
			// A valued term with spaces (from:"Jürgen Weiß") or a bare quoted
			// phrase must appear in that order, not merely hold its words.
			if term.Quoted || len(toks) > 1 {
				tc.phrase = search.Fold(value)
			}
			p.texts = append(p.texts, tc)
			continue
		}
		switch key {
		case "after", "before":
			day, ok := queryDay(term.Value)
			if !ok {
				return nil, search.ErrUnsupportedQuery
			}
			p.meta = append(p.meta, metaCond{kind: key, day: day, not: term.Not})
		case "newer_than", "older_than":
			day, ok := queryAgo(term.Value, now)
			if !ok {
				return nil, search.ErrUnsupportedQuery
			}
			kind := "after"
			if key == "older_than" {
				kind = "before"
			}
			p.meta = append(p.meta, metaCond{kind: kind, day: day, not: term.Not})
		case "larger", "smaller":
			size, ok := querySize(term.Value)
			if !ok {
				return nil, search.ErrUnsupportedQuery
			}
			p.meta = append(p.meta, metaCond{kind: key, size: size, not: term.Not})
		default:
			return nil, search.ErrUnsupportedQuery
		}
	}
	return p, nil
}

func queryDay(value string) (time.Time, bool) {
	for _, layout := range queryDayLayouts {
		if day, err := time.Parse(layout, value); err == nil {
			return day, true
		}
	}
	return time.Time{}, false
}

func queryAgo(value string, now time.Time) (time.Time, bool) {
	if len(value) < 2 {
		return time.Time{}, false
	}
	n, err := strconv.Atoi(value[:len(value)-1])
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	switch strings.ToLower(value[len(value)-1:]) {
	case "d":
		return now.AddDate(0, 0, -n), true
	case "w":
		return now.AddDate(0, 0, -7*n), true
	case "m":
		return now.AddDate(0, -n, 0), true
	case "y":
		return now.AddDate(-n, 0, 0), true
	}
	return time.Time{}, false
}

func querySize(value string) (int64, bool) {
	unit := int64(1)
	switch {
	case strings.HasSuffix(strings.ToLower(value), "k"):
		unit, value = 1<<10, value[:len(value)-1]
	case strings.HasSuffix(strings.ToLower(value), "m"):
		unit, value = 1<<20, value[:len(value)-1]
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n * unit, true
}

func folderMatches(folder, want string) bool {
	want = search.Fold(want)
	if search.Fold(folder) == want {
		return true
	}
	if i := strings.LastIndexAny(folder, "/.\\"); i >= 0 {
		return search.Fold(folder[i+1:]) == want
	}
	return false
}

func (p *plan) folderAllowed(folder string) bool {
	if p.in != "" && !folderMatches(folder, p.in) {
		return false
	}
	for _, ex := range p.exclude {
		if folderMatches(folder, ex) {
			return false
		}
	}
	return true
}

func docFieldText(doc storedDoc, field int) string {
	switch field {
	case fFrom:
		return doc.From
	case fTo:
		return doc.To
	case fCC:
		return doc.Cc
	case fBCC:
		return doc.Bcc
	case fSubject:
		return doc.Subject
	case fList:
		return doc.ListID
	case fBody:
		return doc.Body
	default:
		return strings.Join([]string{
			doc.Subject, doc.From, doc.To, doc.Cc, doc.Bcc, doc.ListID, doc.Body,
		}, "\n")
	}
}

func tokenMatches(token, want string, substring bool) bool {
	return token == want || substring && strings.Contains(token, want)
}

func phraseMatches(tokens, wants []string, substring bool) bool {
	for i := 0; i+len(wants) <= len(tokens); i++ {
		matched := true
		for j, want := range wants {
			if !tokenMatches(tokens[i+j], want, substring) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func (c textCond) matches(doc storedDoc) bool {
	if slices.Contains(c.tokens, attachTerm) {
		return doc.HasAttachment
	}
	text := docFieldText(doc, c.field)
	if c.phrase != "" && !c.substring {
		return strings.Contains(search.Fold(text), c.phrase)
	}
	have := search.Tokenize(text)
	if c.phrase != "" {
		return phraseMatches(have, c.tokens, c.substring)
	}
	for _, want := range c.tokens {
		if !slices.ContainsFunc(have, func(token string) bool {
			return tokenMatches(token, want, c.substring)
		}) {
			return false
		}
	}
	return true
}

func (m metaCond) matches(doc storedDoc) bool {
	date := time.Unix(doc.Date, 0).UTC()
	var ok bool
	switch m.kind {
	case "after":
		ok = !date.Before(m.day)
	case "before":
		ok = date.Before(m.day)
	case "larger":
		ok = doc.Size > m.size
	case "smaller":
		ok = doc.Size < m.size
	}
	if m.not {
		return !ok
	}
	return ok
}

// Search answers q for account from the index. Folders whose UIDVALIDITY or
// records are missing are simply not present in the answer.
func (ix *Index) Search(ctx context.Context, _ string, q search.Query) ([]search.Hit, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := ix.parsePlan(q, time.Now())
	if err != nil {
		return nil, err
	}
	var hits []search.Hit
	err = ix.db.View(func(tx kv.Tx) error {
		type folderInfo struct {
			hash string
			stat folderStat
		}
		var folders []folderInfo
		prefix := "stat/"
		err := tx.Scan(prefix, func(k string, raw []byte) error {
			plain, err := ix.key.Open(raw)
			if err != nil {
				return err
			}
			var st folderStat
			if err := json.Unmarshal(plain, &st); err != nil {
				return fmt.Errorf("%w: %v", errCorrupt, err)
			}
			folders = append(folders, folderInfo{hash: strings.TrimPrefix(k, prefix), stat: st})
			return nil
		})
		if err != nil {
			return err
		}
		for _, f := range folders {
			if !p.folderAllowed(f.stat.Folder) || f.stat.Docs <= 0 {
				continue
			}
			fh, err := ix.searchFolder(tx, f.hash, f.stat, p)
			if err != nil {
				return err
			}
			hits = append(hits, fh...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if !hits[i].Date.Equal(hits[j].Date) {
			return hits[i].Date.After(hits[j].Date)
		}
		if hits[i].Folder != hits[j].Folder {
			return hits[i].Folder < hits[j].Folder
		}
		return hits[i].UID > hits[j].UID
	})
	return hits, nil
}

const (
	bm25k1 = 1.2
	bm25b  = 0.75
)

func (ix *Index) searchFolder(tx kv.Tx, folderHash string, st folderStat, p *plan) ([]search.Hit, error) {
	type req struct {
		field     int
		term      string
		substring bool
	}
	var reqs []req
	var positives, negatives []textCond
	for _, c := range p.texts {
		if c.not {
			negatives = append(negatives, c)
			continue
		}
		positives = append(positives, c)
		for _, tok := range c.tokens {
			reqs = append(reqs, req{field: c.field, term: tok, substring: c.substring})
		}
	}

	// The dictionary supplies exact terms and, for a term marked with *, every
	// token containing its stripped text; candidates are verified against the
	// stored field text.
	type termInfo struct{ hash, term string }
	var dict []termInfo
	dictPrefix := ix.dictPrefix(folderHash)
	if err := tx.Scan(dictPrefix, func(k string, raw []byte) error {
		plain, err := ix.key.Open(raw)
		if err != nil {
			return err
		}
		dict = append(dict, termInfo{hash: strings.TrimPrefix(k, dictPrefix), term: string(plain)})
		return nil
	}); err != nil {
		return nil, err
	}

	candidates := map[uint32]bool{}
	idf := make([]float64, len(reqs))
	if len(reqs) > 0 {
		for i, r := range reqs {
			matchedDocs := map[uint32]bool{}
			var hashes []string
			if r.term == attachTerm {
				hashes = []string{ix.termHash(attachTerm)}
			} else {
				for _, ti := range dict {
					if tokenMatches(ti.term, r.term, r.substring) {
						hashes = append(hashes, ti.hash)
					}
				}
			}
			for _, hash := range hashes {
				raw := tx.Get(ix.termKeyByHash(folderHash, hash))
				if raw == nil {
					continue
				}
				plain, err := ix.key.Open(raw)
				if err != nil {
					return nil, err
				}
				posting, err := decodePosting(plain)
				if err != nil {
					return nil, err
				}
				field := r.field
				if r.term == attachTerm {
					field = fAll
				}
				for uid, c := range posting {
					if c[field] > 0 {
						matchedDocs[uid] = true
					}
				}
			}
			if len(matchedDocs) == 0 {
				return nil, nil
			}
			if i == 0 {
				candidates = matchedDocs
			} else {
				for uid := range candidates {
					if !matchedDocs[uid] {
						delete(candidates, uid)
					}
				}
				if len(candidates) == 0 {
					return nil, nil
				}
			}
			n := float64(st.Docs)
			df := float64(len(matchedDocs))
			idf[i] = math.Log(1 + (n-df+0.5)/(df+0.5))
		}
	} else {
		prefix := ix.docPrefix(folderHash)
		err := tx.Scan(prefix, func(k string, _ []byte) error {
			rest := strings.TrimPrefix(k, prefix)
			_, uidStr, ok := strings.Cut(rest, "/")
			if !ok {
				return nil
			}
			uid, err := strconv.ParseUint(uidStr, 10, 32)
			if err != nil || uid == 0 {
				return nil
			}
			candidates[uint32(uid)] = true
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	avgdl := float64(st.TotalLen) / float64(st.Docs)
	if avgdl <= 0 {
		avgdl = 1
	}
	var snippetTerms []string
	for _, c := range positives {
		for _, tok := range c.tokens {
			if tok != attachTerm {
				snippetTerms = append(snippetTerms, tok)
			}
		}
	}
	var hits []search.Hit
	for uid := range candidates {
		raw := tx.Get(ix.docKey(folderHash, st.Validity, uid))
		if raw == nil {
			continue
		}
		plain, err := ix.key.Open(raw)
		if err != nil {
			return nil, err
		}
		var doc storedDoc
		if err := json.Unmarshal(plain, &doc); err != nil {
			return nil, fmt.Errorf("%w: %v", errCorrupt, err)
		}
		skip := false
		for _, m := range p.meta {
			if !m.matches(doc) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		for _, c := range positives {
			if !c.matches(doc) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		for _, c := range negatives {
			if c.matches(doc) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		dl := float64(doc.Length)
		if dl < 1 {
			dl = 1
		}
		var score float64
		for i, r := range reqs {
			tf := 1.0
			if r.term != attachTerm {
				tf = float64(strings.Count(search.Fold(docFieldText(doc, r.field)), r.term))
			}
			if tf < 1 {
				tf = 1
			}
			score += idf[i] * (tf * (bm25k1 + 1)) / (tf + bm25k1*(1-bm25b+bm25b*dl/avgdl))
		}
		if len(reqs) == 0 {
			score = 1
		}
		hits = append(hits, search.Hit{
			Account: ix.acct, Folder: st.Folder, UIDValidity: st.Validity, UID: uid,
			Date: time.Unix(doc.Date, 0).UTC(), Subject: doc.Subject, From: doc.From,
			Snippet: makeSnippet(doc.Body, snippetTerms), Score: score,
		})
	}
	return hits, nil
}

// makeSnippet is a short window of the document's body around the first word a
// query matched, with ellipses where it was cut. It is only a display hint.
func makeSnippet(body string, terms []string) string {
	words := strings.Fields(body)
	if len(words) == 0 || len(terms) == 0 {
		return ""
	}
	match := -1
	for i, word := range words {
		folded := search.Fold(word)
		for _, want := range terms {
			if strings.Contains(folded, want) {
				match = i
				break
			}
		}
		if match >= 0 {
			break
		}
	}
	if match < 0 {
		match = 0
	}
	start, end := max(0, match-6), min(len(words), match+12)
	text := strings.Join(words[start:end], " ")
	if start > 0 {
		text = "… " + text
	}
	if end < len(words) {
		text += " …"
	}
	if runes := []rune(text); len(runes) > 180 {
		text = string(runes[:179]) + "…"
	}
	return text
}

// errCorpusFull stops a Scan once the corpus cap is reached.
var errCorpusFull = errors.New("fts: corpus full")

// maxCorpusDocs bounds the corpus reader, as an account can hold far more.
const maxCorpusDocs = 5000

// Documents returns every stored document for account, including its capped
// body text, in no particular order. It is the corpus reader for later RAG work.
// At most maxCorpusDocs documents are returned; reaching the cap returns the
// partial set together with errCorpusFull. account must name this index's
// account, else an error is returned rather than mislabelling another file.
func (ix *Index) Documents(ctx context.Context, account string) ([]search.Document, error) {
	if !strings.EqualFold(account, ix.acct) {
		return nil, errors.New("fts: Documents called for a different account")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var docs []search.Document
	err := ix.db.View(func(tx kv.Tx) error {
		return tx.Scan("doc/", func(_ string, raw []byte) error {
			if len(docs) >= maxCorpusDocs {
				return errCorpusFull
			}
			plain, err := ix.key.Open(raw)
			if err != nil {
				return err
			}
			var doc storedDoc
			if err := json.Unmarshal(plain, &doc); err != nil {
				return fmt.Errorf("%w: %v", errCorrupt, err)
			}
			var date time.Time
			if doc.Date != 0 {
				date = time.Unix(doc.Date, 0).UTC()
			}
			docs = append(docs, search.Document{
				Account: account, Folder: doc.Folder, UIDValidity: doc.Validity, UID: doc.UID,
				Date: date, Size: doc.Size, Subject: doc.Subject,
				From: doc.From, To: doc.To, Cc: doc.Cc, Bcc: doc.Bcc,
				ListID: doc.ListID, HasAttachment: doc.HasAttachment, Body: doc.Body,
			})
			return nil
		})
	})
	return docs, err
}

// SetProgress records a resumable full-build position: the folder is indexed up
// to cursor but not yet complete, so an interrupted build resumes rather than
// starting over.
func (ix *Index) SetProgress(ctx context.Context, _ string, folder string, validity, cursor uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	folderHash := ix.folderHash(folder)
	return ix.db.Update(func(tx kv.Tx) error {
		key := ix.statKey(folderHash)
		st, err := ix.loadStat(tx, key)
		if err != nil {
			return err
		}
		if st == nil {
			st = &folderStat{Folder: folder, Validity: validity}
		}
		if st.Validity != validity {
			// Docs indexed under the old validity must not survive it.
			if err := ix.forgetFolderTx(tx, folderHash); err != nil {
				return err
			}
			st = &folderStat{Folder: folder, Validity: validity}
		}
		st.Validity = validity
		st.Schema = indexSchema
		st.Complete = false
		st.Cursor = cursor
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.Put(key, ix.key.Seal(raw))
	})
}

// FolderNames lists the folders the account's index knows.
func (ix *Index) FolderNames(ctx context.Context, _ string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var names []string
	err := ix.db.View(func(tx kv.Tx) error {
		return tx.Scan("stat/", func(_ string, raw []byte) error {
			plain, err := ix.key.Open(raw)
			if err != nil {
				return err
			}
			var st folderStat
			if err := json.Unmarshal(plain, &st); err != nil {
				return fmt.Errorf("%w: %v", errCorrupt, err)
			}
			if st.Folder != "" {
				names = append(names, st.Folder)
			}
			return nil
		})
	})
	return names, err
}

// Prune removes indexed documents of the folder whose UIDs are no longer on the
// server, keeping postings and the term dictionary consistent.
func (ix *Index) Prune(ctx context.Context, _ string, folder string, validity uint32, keep []uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	want := make(map[uint32]bool, len(keep))
	for _, uid := range keep {
		want[uid] = true
	}
	folderHash := ix.folderHash(folder)
	return ix.db.Update(func(tx kv.Tx) error {
		prefix := ix.docPrefix(folderHash)
		valPrefix := strconv.FormatUint(uint64(validity), 10) + "/"
		var remove []uint32
		if err := tx.Scan(prefix, func(k string, _ []byte) error {
			rest := strings.TrimPrefix(k, prefix)
			if !strings.HasPrefix(rest, valPrefix) {
				return nil
			}
			uidStr := strings.TrimPrefix(rest, valPrefix)
			uid, err := strconv.ParseUint(uidStr, 10, 32)
			if err != nil || uid == 0 {
				return nil
			}
			if !want[uint32(uid)] {
				remove = append(remove, uint32(uid))
			}
			return nil
		}); err != nil {
			return err
		}
		if len(remove) == 0 {
			return nil
		}
		statKey := ix.statKey(folderHash)
		st, err := ix.loadStat(tx, statKey)
		if err != nil {
			return err
		}
		for _, uid := range remove {
			dk := ix.docKey(folderHash, validity, uid)
			raw := tx.Get(dk)
			if raw == nil {
				continue
			}
			plain, err := ix.key.Open(raw)
			if err != nil {
				return err
			}
			var doc storedDoc
			if err := json.Unmarshal(plain, &doc); err != nil {
				return fmt.Errorf("%w: %v", errCorrupt, err)
			}
			tokens, _ := documentTokens(doc)
			for term := range tokens {
				tk := ix.termKey(folderHash, term)
				tr := tx.Get(tk)
				if tr == nil {
					continue
				}
				tp, err := ix.key.Open(tr)
				if err != nil {
					return err
				}
				entries, err := decodePosting(tp)
				if err != nil {
					return err
				}
				delete(entries, uid)
				if len(entries) == 0 {
					if err := tx.Delete(tk); err != nil {
						return err
					}
					if term != attachTerm {
						if err := tx.Delete(ix.dictKey(folderHash, term)); err != nil {
							return err
						}
					}
				} else if err := tx.Put(tk, ix.key.Seal(encodePosting(entries))); err != nil {
					return err
				}
			}
			if err := tx.Delete(dk); err != nil {
				return err
			}
			if st != nil {
				st.Docs--
				st.TotalLen -= int64(doc.Length)
			}
		}
		if st != nil {
			if st.Docs <= 0 && !st.Complete {
				return tx.Delete(statKey)
			}
			raw, err := json.Marshal(st)
			if err != nil {
				return err
			}
			return tx.Put(statKey, ix.key.Seal(raw))
		}
		return nil
	})
}
