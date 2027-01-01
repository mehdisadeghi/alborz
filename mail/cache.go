package mail

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/memo"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// A stale listing is served, then checked behind the page with one STATUS.
const (
	listingFreshFor = 30 * time.Second
	listingKeepFor  = 24 * time.Hour
)

type listingState int

const (
	listingMiss listingState = iota
	// The watcher saw the folder move under it; no page is drawn from it.
	listingChanged
	listingStale
	listingFresh
)

// It cannot occur in a folder name, so a prefix finds every view of one.
const listingSep = "\x00"

// Every search makes an entry.
const maxListingEntries = 512

// A view's order is a UID per message, 400 KB for a folder of a hundred
// thousand, and a conversation view's twice that and a word per thread;
// these bound every order held: 16 MiB in four-byte words, and a search
// across two hundred folders of forty accounts, twice.
const (
	maxHeldWords  = 4 << 20
	maxHeldOrders = 16 << 10
)

func listingView(folder, query, view, sortKey, sortDir, algo string) string {
	if query == "" && view == "" && sortKey == "" && sortDir == "" && algo == "" {
		return folder
	}
	return strings.Join([]string{folder, query, view, sortKey, sortDir, algo, queryDays(query, time.Now())}, listingSep)
}

// Merged entries are keyed by role with a "#" prefix.
type listingEntry struct {
	sb              Rail
	msgs            []IMAPMessage
	total           int
	perPage         int
	page            int
	sortSupported   bool
	threadAlgorithm imap.ThreadAlgorithm
	// A search's bare terms reached only the headers.
	headersOnly bool
	snap        *imap.StatusData
	// snaps holds one folder's STATUS per folder a merged entry was read
	// from, so revalidation can ask each of them, not just the primary.
	snaps   map[string]*imap.StatusData
	fetched time.Time
	lastUse time.Time
	// Known wrong, as against merely aged.
	changed bool
}

type listingKey struct{ user, view string }

func newListingCache(keepFor time.Duration, sidebars *memo.Memo[Rail], bodies *bodyCache) *listingCache {
	return &listingCache{
		keepFor: keepFor, accountSidebars: sidebars, bodies: bodies,
		entries: make(map[listingKey]*listingEntry), orders: make(map[listingKey]*heldOrder), refreshing: make(map[listingKey]bool),
		flights: make(map[listingKey]*listingFlight), generation: make(map[string]uint64), searches: make(map[string]*searchRun),
	}
}

type listingCache struct {
	keepFor         time.Duration
	accountSidebars *memo.Memo[Rail]
	bodies          *bodyCache

	mu         sync.Mutex
	entries    map[listingKey]*listingEntry
	orders     map[listingKey]*heldOrder
	heldWords  int
	refreshing map[listingKey]bool
	flights    map[listingKey]*listingFlight
	generation map[string]uint64
	searches   map[string]*searchRun
}

// searchRun is a search of every folder, withdrawn by the next one on any account it asks.
type searchRun struct{ cancel context.CancelCauseFunc }

// supersede makes this search the one each user's folders are searched for: an older search
// still asking them stops before its next folder, so a reader typing on queues no scans behind
// the one they wait for. done releases the users.
func (lc *listingCache) supersede(ctx context.Context, users []string) (work context.Context, done func()) {
	work, cancel := context.WithCancelCause(ctx)
	run := &searchRun{cancel}
	lc.mu.Lock()
	for _, user := range users {
		if older := lc.searches[user]; older != nil {
			older.cancel(alborz.ErrSuperseded)
		}
		lc.searches[user] = run
	}
	lc.mu.Unlock()
	return work, func() {
		lc.mu.Lock()
		for _, user := range users {
			if lc.searches[user] == run {
				delete(lc.searches, user)
			}
		}
		lc.mu.Unlock()
		cancel(nil)
	}
}

// messageOrder is a view's messages in the list's order. A conversation view
// also holds each message's depth and the place each conversation starts.
type messageOrder struct {
	uids   []imap.UID
	depths []int32
	starts []int32
}

func (o messageOrder) words() int {
	return len(o.uids) + len(o.depths) + len(o.starts)
}

// heldOrder is never written once held.
type heldOrder struct {
	messageOrder
	lastUse time.Time
}

// The order a view's pages and neighbours are cut from: sortKey "" is by date, as the list is.
// algo and rank say which index answered a search, so relevance and per-algo orders do not share one.
func orderView(folder, query, view, sortKey string, reverse bool, algo string, rank bool) string {
	if sortKey == "" {
		sortKey = "date"
	}
	return strings.Join([]string{folder, query, view, sortKey, map[bool]string{true: "desc", false: "asc"}[reverse], algo, map[bool]string{true: "rank", false: "order"}[rank], queryDays(query, time.Now())}, listingSep)
}

// order returns a view's order, asking the server once until its folder changes.
func (lc *listingCache) order(user, view string, ask func() (messageOrder, error)) (messageOrder, error) {
	if !lc.keeps() {
		return ask()
	}
	if o, ok := lc.heldOrder(user, view); ok {
		return o, nil
	}
	generation := lc.epoch(user)
	o, err := ask()
	if err != nil {
		return messageOrder{}, err
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	// A change while the server answered leaves the answer unheld.
	if lc.generation[user] != generation || o.words() > maxHeldWords {
		return o, nil
	}
	k := listingKey{user, view}
	if old := lc.orders[k]; old != nil {
		lc.heldWords -= old.words()
	}
	lc.orders[k] = &heldOrder{messageOrder: o, lastUse: time.Now()}
	lc.heldWords += o.words()
	if lc.heldWords > maxHeldWords || len(lc.orders) > maxHeldOrders {
		// Down to three quarters at once, so a search across many folders sorts the orders once, not per folder.
		keys := slices.SortedFunc(maps.Keys(lc.orders), func(a, b listingKey) int {
			return lc.orders[a].lastUse.Compare(lc.orders[b].lastUse)
		})
		for _, old := range keys {
			if lc.heldWords <= maxHeldWords*3/4 && len(lc.orders) <= maxHeldOrders*3/4 {
				break
			}
			lc.heldWords -= lc.orders[old].words()
			delete(lc.orders, old)
		}
	}
	return o, nil
}

func (lc *listingCache) heldOrder(user, view string) (messageOrder, bool) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	o := lc.orders[listingKey{user, view}]
	if o == nil || time.Since(o.lastUse) > lc.keepFor {
		return messageOrder{}, false
	}
	o.lastUse = time.Now()
	return o.messageOrder, true
}

// Called with lc.mu held.
func (lc *listingCache) dropOrders(user string, match func(view string) bool) {
	for k, o := range lc.orders {
		if k.user == user && match(k.view) {
			lc.heldWords -= o.words()
			delete(lc.orders, k)
		}
	}
}

// reorder drops a folder's orders: its messages or their flags moved.
func (lc *listingCache) reorder(user, folder string) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.dropOrders(user, func(view string) bool { return shows(view, folder) })
}

type listingFlight struct {
	done     chan struct{}
	entry    *listingEntry
	err      error
	queued   bool
	withdraw context.CancelFunc
	takeover func() (*listingEntry, error)
}

func listingPage(view string, page, perPage int) string {
	if page == 0 {
		return view
	}
	return fmt.Sprintf("%s%spage=%d&size=%d", view, listingSep, page, perPage)
}

func (e *listingEntry) validity() uint32 {
	if e.snap == nil {
		return 0
	}
	return e.snap.UIDValidity
}

// A reader never waits behind a speculative fetch not yet on the connection.
func (lc *listingCache) load(ctx context.Context, user, view string, perPage int, speculative bool, fetch func(context.Context) (*listingEntry, error)) (*listingEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !lc.keeps() {
		return fetch(ctx)
	}
	lc.mu.Lock()
	generation := lc.generation[user]
	k := listingKey{user, fmt.Sprintf("%s%ssize=%d&generation=%d", view, listingSep, perPage, generation)}
	f := lc.flights[k]
	if f == nil {
		f = &listingFlight{done: make(chan struct{}), queued: speculative}
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), alborz.ScanTimeout)
		f.withdraw = cancel
		work = alborz.WithIMAPStart(work, func() bool {
			lc.mu.Lock()
			defer lc.mu.Unlock()
			f.queued = false
			return f.takeover == nil
		})
		lc.flights[k] = f
		go func() {
			defer cancel()
			if e, state := lc.lookup(user, view, perPage); e != nil && state == listingFresh {
				f.entry = e
			} else {
				f.entry, f.err = fetch(work)
				lc.mu.Lock()
				f.queued = false
				takeover := f.takeover
				lc.mu.Unlock()
				if takeover != nil {
					f.entry, f.err = takeover()
				}
				if f.err == nil && f.entry != nil {
					lc.storeAt(user, view, f.entry, generation)
				}
			}
			lc.mu.Lock()
			delete(lc.flights, k)
			close(f.done)
			lc.mu.Unlock()
		}()
	} else if f.queued && !speculative {
		f.queued = false
		f.withdraw()
		f.takeover = func() (*listingEntry, error) {
			work, cancel := context.WithTimeout(context.WithoutCancel(ctx), alborz.ScanTimeout)
			defer cancel()
			return fetch(work)
		}
	}
	lc.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-f.done:
		if f.entry == nil {
			return nil, f.err
		}
		return f.entry.snapshot(), f.err
	}
}

func (lc *listingCache) keeps() bool {
	return lc.keepFor > 0
}

func (lc *listingCache) epoch(user string) uint64 {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	return lc.generation[user]
}

func (lc *listingCache) message(user, view string, uid imap.UID, perPage int) (*listingEntry, Place, bool) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	var found *listingEntry
	for k, e := range lc.entries {
		inView := k.view == view || strings.HasPrefix(k.view, view+listingSep+"page=")
		if k.user != user || !inView || e.perPage != perPage || e.row(uid) == nil {
			continue
		}
		if found == nil || e.fetched.After(found.fetched) {
			found = e
		}
	}
	if found == nil {
		return nil, Place{}, false
	}
	found.lastUse = time.Now()
	held := func(page int) *listingEntry {
		if e := lc.entries[listingKey{user, listingPage(view, page, perPage)}]; e != nil && e.perPage == perPage && found.adjoins(e) {
			return e
		}
		return nil
	}
	var place Place
	var placed bool
	place.Newer, place.Older, place.Position, place.Total, placed = found.neighbours(uid, held(found.page-1), held(found.page+1))
	return found.snapshot(), place, placed
}

// listingSpec refetches a view without the request that first asked for it.
type listingSpec struct {
	mbox, query, view, sortKey, sortDir string
	// algo names the search index the list is answered from; empty is the default.
	algo   string
	thread imap.UID
}

func (spec listingSpec) reverse() bool {
	if spec.sortDir != "" {
		return spec.sortDir == "desc"
	}
	return sortKeys[spec.sortKey].descends
}

func (e *listingEntry) absorb(other *listingEntry) {
	e.msgs = append(e.msgs, other.msgs...)
	e.total += other.total
	e.headersOnly = e.headersOnly || other.headersOnly
	e.sortSupported = e.sortSupported && other.sortSupported
	for name, st := range other.snaps {
		if e.snaps == nil {
			e.snaps = map[string]*imap.StatusData{}
		}
		e.snaps[name] = st
	}
}

func (e *listingEntry) snapshot() *listingEntry {
	return &listingEntry{
		sb:              e.sb.Clone(),
		msgs:            append([]IMAPMessage(nil), e.msgs...),
		total:           e.total,
		perPage:         e.perPage,
		page:            e.page,
		sortSupported:   e.sortSupported,
		threadAlgorithm: e.threadAlgorithm,
		snap:            e.snap,
		snaps:           maps.Clone(e.snaps),
		headersOnly:     e.headersOnly,
	}
}

func (lc *listingCache) lookup(user, view string, perPage int) (*listingEntry, listingState) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	e, ok := lc.entries[listingKey{user, view}]
	if !ok || e.perPage != perPage {
		return nil, listingMiss
	}
	e.lastUse = time.Now()
	if e.changed {
		return e.snapshot(), listingChanged
	}
	if time.Since(e.fetched) > listingFreshFor {
		return e.snapshot(), listingStale
	}
	return e.snapshot(), listingFresh
}

func (lc *listingCache) pageSize(user, view string, fallback int) int {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if e, ok := lc.entries[listingKey{user, view}]; ok {
		return e.perPage
	}
	return fallback
}

// A changed entry is read again at the size the page needs.
func (lc *listingCache) heldSize(user, view string) int {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if e, ok := lc.entries[listingKey{user, view}]; ok && !e.changed {
		return e.perPage
	}
	return 0
}

// A merge window holds rows only by what the merge compares. A row is told by its folder as much as by
// its number, since two folders can hold the same UID with different messages.
func (lc *listingCache) fill(user, view string, rows []IMAPMessage) {
	type uidAt struct {
		mailbox string
		uid     imap.UID
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	e := lc.entries[listingKey{user, view}]
	if e == nil {
		return
	}
	whole := make(map[uidAt]IMAPMessage, len(rows))
	for _, r := range rows {
		whole[uidAt{r.Mailbox, r.UID}] = r
	}
	for i, m := range e.msgs {
		if r, ok := whole[uidAt{m.Mailbox, m.UID}]; ok && m.BodyStructure == nil {
			e.msgs[i] = r
		}
	}
}

func (lc *listingCache) storeAt(user, view string, e *listingEntry, generation uint64) {
	if !lc.keeps() {
		return
	}
	kept := e.snapshot()
	now := time.Now()
	kept.fetched, kept.lastUse, kept.changed = now, now, false
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.generation[user] != generation {
		return
	}
	if kept.sb.Mailboxes != nil {
		lc.accountSidebars.Put(user, kept.sb.Clone())
	}
	if kept.snap != nil {
		lc.bodies.observe(user, kept.snap.Mailbox, kept.snap.UIDValidity)
	}
	lc.entries[listingKey{user, view}] = kept
	maps.DeleteFunc(lc.entries, func(_ listingKey, old *listingEntry) bool { return time.Since(old.lastUse) > lc.keepFor })
	for len(lc.entries) > maxListingEntries {
		var oldestKey listingKey
		var oldest time.Time
		for k, e := range lc.entries {
			if oldest.IsZero() || e.lastUse.Before(oldest) {
				oldestKey, oldest = k, e.lastUse
			}
		}
		delete(lc.entries, oldestKey)
	}
}

func (lc *listingCache) markSeen(user, folder string, uid imap.UID) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	moved := false
	for k, e := range lc.entries {
		if k.user != user {
			continue
		}
		for i := range e.msgs {
			m := &e.msgs[i]
			if m.UID != uid || m.Mailbox != folder || m.HasFlag(imap.FlagSeen) {
				continue
			}
			e.reflag(m, folder, append(append([]imap.Flag(nil), m.Flags...), imap.FlagSeen))
			moved = true
		}
	}
	if moved {
		lc.railUnseen(user, folder, -1)
	}
}

func (lc *listingCache) railUnseen(user, folder string, delta int) {
	lc.accountSidebars.Update(user, func(sb Rail) Rail {
		sb = sb.Clone()
		sb.adjustUnseen(folder, delta)
		return sb
	})
}

// An expunge renumbers sequence numbers, so a stale page is left to renew.
func (lc *listingCache) setFlags(user, folder string, seqNum uint32, flags []imap.Flag) {
	lc.mu.Lock()
	defer lc.mu.Unlock()

	pinChanged, found := false, false
	for k, e := range lc.entries {
		if k.user != user || !shows(k.view, folder) {
			continue
		}
		for _, m := range e.msgs {
			if m.Mailbox != folder || m.SeqNum != seqNum {
				continue
			}
			found = true
			var before []imap.Flag
			if m.FetchMessageBuffer != nil {
				before = m.Flags
			}
			if pinTransition(before, flags) {
				pinChanged = true
			}
		}
	}
	if !found {
		// A complete flag set may have removed the pin; the old state is unknown.
		pinChanged = true
		lc.bodies.discard(user, folder, nil)
	}

	lc.dropOrders(user, func(view string) bool { return shows(view, folder) })
	if pinChanged {
		lc.bodies.clearPlaces(user, folder)
	}
	moved := 0
	for k, e := range lc.entries {
		if k.user != user {
			continue
		}
		if e.fetched.IsZero() {
			if pinChanged && shows(k.view, folder) {
				for i := range e.msgs {
					m := &e.msgs[i]
					if m.Mailbox == folder && m.SeqNum == seqNum {
						lc.bodies.discard(user, folder, []imap.UID{m.UID})
					}
				}
				delete(lc.entries, k)
			}
			continue
		}
		for i := range e.msgs {
			m := &e.msgs[i]
			if m.Mailbox != folder || m.SeqNum != seqNum {
				continue
			}
			if d := e.reflag(m, folder, append([]imap.Flag(nil), flags...)); d != 0 {
				moved = d
			}
			lc.bodies.flags(user, folder, []imap.UID{m.UID}, imap.StoreFlagsSet, flags)
		}
		if pinChanged && shows(k.view, folder) {
			delete(lc.entries, k)
		}
	}
	if moved != 0 {
		lc.railUnseen(user, folder, moved)
	}
}

// Filtered views are dropped: their membership may have changed.
func (lc *listingCache) flags(user, folder string, uids []imap.UID, op imap.StoreFlagsOp, flags []imap.Flag) {
	among := uidSet(uids)
	lc.mu.Lock()
	defer lc.mu.Unlock()

	pinChanged, found := false, false
	if flagIn(flags, PinFlag) || op == imap.StoreFlagsSet {
		for k, e := range lc.entries {
			if k.user != user || !shows(k.view, folder) {
				continue
			}
			for _, m := range e.msgs {
				if !among[m.UID] {
					continue
				}
				found = true
				var before []imap.Flag
				if m.FetchMessageBuffer != nil {
					before = m.Flags
				}
				if pinTransition(before, changedFlags(before, op, flags)) {
					pinChanged = true
				}
			}
		}
	}
	if !found && (flagIn(flags, PinFlag) || op == imap.StoreFlagsSet) {
		pinChanged = true
	}

	lc.generation[user]++
	lc.dropOrders(user, func(view string) bool { return shows(view, folder) })
	deltas := make(map[imap.UID]int)
	shown := make(map[imap.UID]bool)
	for k, e := range lc.entries {
		if k.user != user {
			continue
		}
		// A pin changes every row's neighbours, including the plain folder entry.
		if pinChanged && shows(k.view, folder) {
			delete(lc.entries, k)
			continue
		}
		if strings.HasPrefix(k.view, "#") || strings.HasPrefix(k.view, folder+listingSep) && !strings.HasPrefix(k.view, folder+listingSep+"page=") {
			delete(lc.entries, k)
			continue
		}
		if k.view != folder && !strings.HasPrefix(k.view, folder+listingSep+"page=") {
			continue
		}
		for i := range e.msgs {
			m := &e.msgs[i]
			if !among[m.UID] {
				continue
			}
			shown[m.UID] = true
			if d := e.reflag(m, folder, changedFlags(m.Flags, op, flags)); d != 0 {
				deltas[m.UID] = d
			}
		}
		e.fetched = time.Time{}
	}
	for _, delta := range deltas {
		lc.railUnseen(user, folder, delta)
	}
	// Messages no cached page shows moved the unseen count by an unknown amount.
	if len(shown) < len(uids) && (op == imap.StoreFlagsSet || slices.Contains(flags, imap.FlagSeen)) {
		lc.accountSidebars.Stale(user)
	}
	lc.bodies.flags(user, folder, uids, op, flags)
}

// A whole view can be a hundred thousand UIDs, walked under the caches' locks.
func uidSet(uids []imap.UID) map[imap.UID]bool {
	set := make(map[imap.UID]bool, len(uids))
	for _, uid := range uids {
		set[uid] = true
	}
	return set
}

// The buffer is copied: pages being rendered share it.
func (e *listingEntry) reflag(m *IMAPMessage, folder string, flags []imap.Flag) int {
	was := m.HasFlag(imap.FlagSeen)
	buf := *m.FetchMessageBuffer
	buf.Flags = flags
	m.FetchMessageBuffer = &buf
	now := m.HasFlag(imap.FlagSeen)
	if now == was {
		return 0
	}
	delta := 1
	if now {
		delta = -1
	}
	e.sb.adjustUnseen(folder, delta)
	return delta
}

func (e *listingEntry) row(uid imap.UID) *IMAPMessage {
	for i := range e.msgs {
		if e.msgs[i].UID == uid {
			return &e.msgs[i]
		}
	}
	return nil
}

func (e *listingEntry) neighbours(uid imap.UID, before, after *listingEntry) (newer, older imap.UID, pos, total int, found bool) {
	i := slices.IndexFunc(e.msgs, func(m IMAPMessage) bool { return m.UID == uid })
	if i < 0 {
		return 0, 0, 0, 0, false
	}
	switch {
	case i > 0:
		newer = e.msgs[i-1].UID
	case e.page == 0:
	case before != nil && len(before.msgs) > 0:
		newer = before.msgs[len(before.msgs)-1].UID
	default:
		return 0, 0, 0, 0, false
	}
	switch {
	case i+1 < len(e.msgs):
		older = e.msgs[i+1].UID
	case e.total <= e.page*e.perPage+len(e.msgs):
	case after != nil && len(after.msgs) > 0:
		older = after.msgs[0].UID
	default:
		return 0, 0, 0, 0, false
	}
	return newer, older, e.page*e.perPage + i + 1, e.total, true
}

// An arrival moves UIDNEXT, an expunge the total.
func (e *listingEntry) adjoins(other *listingEntry) bool {
	return e.snap != nil && other.snap != nil && e.total == other.total &&
		e.snap.UIDValidity == other.snap.UIDValidity && e.snap.UIDNext == other.snap.UIDNext
}

func (lc *listingCache) claim(user, view string) bool {
	if !lc.keeps() {
		return false
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	k := listingKey{user, view}
	if lc.refreshing[k] {
		return false
	}
	lc.refreshing[k] = true
	return true
}

func (lc *listingCache) release(user, view string) {
	lc.mu.Lock()
	delete(lc.refreshing, listingKey{user, view})
	lc.mu.Unlock()
}

func (lc *listingCache) stale(user, folder string) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.generation[user]++
	lc.dropOrders(user, func(view string) bool { return shows(view, folder) })
	for k, e := range lc.entries {
		if k.user == user && shows(k.view, folder) {
			e.fetched, e.changed = time.Time{}, true
		}
	}
}

func (p *Mailboxes) revalidate(s *alborz.Login, view string, e *listingEntry, folders func(*imapclient.Client) ([]string, error), fetch func(*imapclient.Client) (*listingEntry, error)) {
	user := s.Username()
	if !p.listings.claim(user, view) {
		return
	}
	generation := p.listings.epoch(user)
	go func() {
		defer p.listings.release(user, view)
		var fresh *listingEntry
		err := s.DoIMAPBackground(func(c *imapclient.Client) error {
			names, err := folders(c)
			if err != nil || len(names) == 0 {
				return err
			}
			// A merged view reads several folders, each snapshotted at fetch;
			// any one of them moving means the held list is wrong.
			changed := false
			for _, name := range names {
				st, err := c.Status(name, listingStatusOptions(c)).Wait()
				if err != nil {
					return err
				}
				want := e.snaps[name]
				if want == nil && len(names) == 1 {
					want = e.snap
				}
				if !statusUnchanged(want, st) {
					changed = true
				}
			}
			if !changed {
				p.listings.refresh(user, view)
				return nil
			}
			for _, name := range names {
				p.folderMoved(user, name)
			}
			fresh, err = fetch(c)
			return err
		})
		if err == nil && fresh != nil {
			p.listings.storeAt(user, view, fresh, generation)
		}
	}()
}

func (lc *listingCache) refresh(user, view string) {
	lc.mu.Lock()
	if e, ok := lc.entries[listingKey{user, view}]; ok {
		// Confirmed unchanged: the entry is fresh again, not merely re-timed.
		e.fetched, e.changed = time.Now(), false
	}
	lc.mu.Unlock()
}

// Merged views' role names hide which folders they map to.
func shows(view, folder string) bool {
	return view == folder || strings.HasPrefix(view, folder+listingSep) || strings.HasPrefix(view, "#")
}

func (lc *listingCache) evict(user, folder string) {
	lc.drop(user, func(view string) bool { return shows(view, folder) })
}

func (lc *listingCache) evictAll(user string) {
	lc.drop(user, func(string) bool { return true })
}

func (lc *listingCache) drop(user string, match func(view string) bool) {
	lc.mu.Lock()
	lc.generation[user]++
	maps.DeleteFunc(lc.entries, func(k listingKey, _ *listingEntry) bool { return k.user == user && match(k.view) })
	lc.dropOrders(user, match)
	lc.mu.Unlock()
	lc.accountSidebars.Stale(user)
}

// HIGHESTMODSEQ also moves on flag changes.
func listingStatusOptions(c *imapclient.Client) *imap.StatusOptions {
	opts := &imap.StatusOptions{
		NumMessages: true,
		UIDNext:     true,
		UIDValidity: true,
		NumUnseen:   true,
	}
	if c.Caps().Has(imap.CapCondStore) {
		opts.HighestModSeq = true
	}
	return opts
}

func statusUnchanged(a, b *imap.StatusData) bool {
	if a == nil || b == nil {
		return false
	}
	eq := func(x, y *uint32) bool { return x != nil && y != nil && *x == *y }
	return a.UIDValidity == b.UIDValidity && a.UIDNext == b.UIDNext &&
		eq(a.NumMessages, b.NumMessages) && eq(a.NumUnseen, b.NumUnseen) &&
		a.HighestModSeq == b.HighestModSeq
}

// held is a copy of every distinct row the users' listings hold and do not know to be wrong, each
// naming its account, less those in junk and trash.
func (lc *listingCache) held(users map[string]bool) []IMAPMessage {
	type ref struct {
		account, folder string
		uid             imap.UID
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	seen := map[ref]bool{}
	var out []IMAPMessage
	for k, e := range lc.entries {
		if !users[k.user] || e.changed {
			continue
		}
		merged, isMerged := strings.CutPrefix(k.view, "#")
		merged, _, _ = strings.Cut(merged, listingSep)
		for _, m := range e.msgs {
			role := strings.ToLower(merged)
			if !isMerged {
				role = folderRole(e.sb.Mailboxes, m.Mailbox)
			}
			if m.Account == "" {
				m.Account = k.user
			}
			r := ref{m.Account, m.Mailbox, m.UID}
			if role == "junk" || role == "trash" || seen[r] {
				continue
			}
			seen[r] = true
			out = append(out, m)
		}
	}
	return out
}
