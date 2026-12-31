package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/memo"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// A held message answers for each part it holds and no other, and a second
// part joins the first instead of replacing it.
func TestBodyHoldsEachFetchedPart(t *testing.T) {
	bc := newBodyCache(bodyKeepFor)
	k := bodyKey{user: "u", mbox: "INBOX", validity: 1, uid: 7}
	bc.observe(k.user, k.mbox, k.validity)
	text, html := []int{1}, []int{2}
	token := bc.claim(k, text)
	bc.put(k.user, k.mbox, k.validity, token, &cachedBody{
		parts: map[string]*imapclient.FetchMessageBuffer{partKey(text): {UID: k.uid}}, part: text})
	if bc.current(k.user, k.mbox, k.uid, html) != nil {
		t.Fatal("an unheld part answered from the cache")
	}
	token = bc.claim(k, html)
	bc.put(k.user, k.mbox, k.validity, token, &cachedBody{
		parts: map[string]*imapclient.FetchMessageBuffer{partKey(html): {UID: k.uid}}, part: html})
	for _, part := range [][]int{text, html} {
		if b := bc.current(k.user, k.mbox, k.uid, part); b == nil || !b.holds(part) {
			t.Fatalf("held part %v did not answer", part)
		}
	}
	if b := bc.current(k.user, k.mbox, k.uid, nil); b == nil || !slicesEqual(b.part, text) {
		t.Fatal("an unnamed open did not keep the first part held")
	}
}

func slicesEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestBodyIdentityAndFlagWrite(t *testing.T) {
	bc := newBodyCache(bodyKeepFor)
	k := bodyKey{user: "u", mbox: "INBOX", validity: 1, uid: 7}
	part := []int{1}
	bc.observe(k.user, k.mbox, k.validity)
	token := bc.claim(k, part)
	bc.put(k.user, k.mbox, k.validity, token, &cachedBody{parts: map[string]*imapclient.FetchMessageBuffer{partKey(part): {UID: k.uid}}, part: part})
	if bc.entries[bodyKey{k.user, k.mbox, 2, k.uid}] != nil {
		t.Fatal("body survived a UIDVALIDITY change")
	}
	bc.flags(k.user, k.mbox, []imap.UID{k.uid}, imap.StoreFlagsAdd, []imap.Flag{imap.FlagFlagged})
	bc.put(k.user, k.mbox, k.validity, token, &cachedBody{parts: map[string]*imapclient.FetchMessageBuffer{partKey(part): {UID: k.uid}}, part: part})
	b := bc.current(k.user, k.mbox, k.uid, part)
	if b == nil || len(b.parts[partKey(part)].Flags) != 1 || b.parts[partKey(part)].Flags[0] != imap.FlagFlagged {
		t.Fatal("prefetch overwrote confirmed flags")
	}
}

func TestBodyExpiresUnread(t *testing.T) {
	bc := newBodyCache(bodyKeepFor)
	bc.observe("u", "INBOX", 1)
	for _, uid := range []imap.UID{7, 8} {
		token := bc.claim(bodyKey{"u", "INBOX", 1, uid}, []int{1})
		bc.put("u", "INBOX", 1, token, &cachedBody{parts: map[string]*imapclient.FetchMessageBuffer{partKey([]int{1}): {UID: uid}}, part: []int{1}})
	}
	bc.entries[bodyKey{"u", "INBOX", 1, 7}].lastUse = time.Now().Add(-bodyKeepFor - time.Second)
	bc.entries[bodyKey{"u", "INBOX", 1, 8}].lastUse = time.Now().Add(-bodyKeepFor + time.Minute)
	if bc.current("u", "INBOX", 7, nil) != nil || bc.entries[bodyKey{"u", "INBOX", 1, 7}] != nil {
		t.Error("a body unread for longer than a login lasts was still held")
	}
	if bc.current("u", "INBOX", 8, nil) == nil {
		t.Fatal("a body within its lifetime was dropped")
	}
	if b := bc.entries[bodyKey{"u", "INBOX", 1, 8}]; time.Since(b.lastUse) > time.Minute {
		t.Error("reading a body did not renew its lifetime")
	}
}

func TestListingFetchOutlivesItsFirstReader(t *testing.T) {
	lc := newListingCache(listingKeepFor, memo.NewBackground[Rail](listingFreshFor), newBodyCache(bodyKeepFor))
	started, finish := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := lc.load(ctx, "u", "INBOX", 25, false, func(work context.Context) (*listingEntry, error) {
			close(started)
			<-finish
			if err := work.Err(); err != nil {
				return nil, err
			}
			return &listingEntry{perPage: 25, total: 7}, nil
		})
		first <- err
	}()
	<-started
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first reader: %v", err)
	}
	close(finish)
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	e, err := lc.load(ctx, "u", "INBOX", 25, false, func(context.Context) (*listingEntry, error) {
		t.Error("a second fetch was started")
		return nil, errors.New("duplicate fetch")
	})
	if err != nil || e == nil || e.total != 7 {
		t.Fatalf("second reader: %v, %v", e, err)
	}
}

func TestMailboxResetInvalidatesBodiesAndPendingWrites(t *testing.T) {
	bc := newBodyCache(bodyKeepFor)
	k := bodyKey{user: "u", mbox: "INBOX", validity: 1, uid: 7}
	bc.observe(k.user, k.mbox, k.validity)
	token := bc.claim(k, []int{1})
	bc.put(k.user, k.mbox, k.validity, token, &cachedBody{parts: map[string]*imapclient.FetchMessageBuffer{partKey([]int{1}): {UID: k.uid}}, part: []int{1}})
	bc.seen[k] = 1
	if bc.current(k.user, k.mbox, k.uid, nil) == nil {
		t.Fatal("body requires a listing")
	}
	bc.cancelSeen(k.user, k.mbox, []imap.UID{k.uid})
	if bc.seen[k] != 0 {
		t.Fatal("explicit write left an automatic read pending")
	}
	bc.seen[k] = 2
	bc.observe(k.user, k.mbox, 2)
	bc.put(k.user, k.mbox, k.validity, token, &cachedBody{parts: map[string]*imapclient.FetchMessageBuffer{partKey([]int{1}): {UID: k.uid}}, part: []int{1}})
	if bc.current(k.user, k.mbox, k.uid, nil) != nil || bc.seen[k] != 0 || bc.fetching[k] != 0 {
		t.Fatal("mailbox reset retained old identities")
	}
}

func TestListingFetchCannotUndoInvalidation(t *testing.T) {
	lc := newListingCache(listingKeepFor, memo.NewBackground[Rail](listingFreshFor), newBodyCache(bodyKeepFor))
	_, err := lc.load(context.Background(), "u", "INBOX", 25, false, func(context.Context) (*listingEntry, error) {
		lc.evict("u", "INBOX")
		return &listingEntry{perPage: 25, total: 3}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := lc.lookup("u", "INBOX", 25); e != nil {
		t.Fatal("an invalidated fetch repopulated the cache")
	}
}

func TestRemovedBodyCannotReturnFromPrefetch(t *testing.T) {
	bc := newBodyCache(bodyKeepFor)
	bc.observe("u", "INBOX", 1)
	for _, uid := range []imap.UID{7, 8} {
		k := bodyKey{"u", "INBOX", 1, uid}
		token := bc.claim(k, []int{1})
		bc.put("u", "INBOX", 1, token, &cachedBody{parts: map[string]*imapclient.FetchMessageBuffer{partKey([]int{1}): {UID: uid}}, part: []int{1}})
		bc.seen[k] = token
	}
	k := bodyKey{"u", "INBOX", 1, 7}
	token := bc.fetching[k]
	bc.discard("u", "INBOX", []imap.UID{7})
	bc.put("u", "INBOX", 1, token, &cachedBody{parts: map[string]*imapclient.FetchMessageBuffer{partKey([]int{1}): {UID: 7}}, part: []int{1}})
	if bc.current("u", "INBOX", 7, nil) != nil || bc.seen[k] != 0 {
		t.Fatal("removed message retained a body or pending read")
	}
	if bc.current("u", "INBOX", 8, nil) == nil {
		t.Fatal("removing one message discarded another")
	}
	bc.discard("u", "INBOX", nil)
	if len(bc.entries) != 0 || len(bc.fetching) != 0 || len(bc.seen) != 0 {
		t.Fatal("emptying the mailbox retained cached messages")
	}
}

// A query that searches text is a scan of the folder, so it gets the scan's class and bound; one
// that reads the headers keeps the foreground round trip.
func TestATextSearchTakesTheScanBound(t *testing.T) {
	for _, q := range []string{"report", "from:eve"} {
		if class, bound := listingBudget(listingSpec{query: q}); class != alborz.IMAPForeground || bound != alborz.RoundTripTimeout {
			t.Errorf("%q is asked in class %d for %v, want the foreground round trip", q, class, bound)
		}
	}
	for _, q := range []string{"text:report", `text:"report design"`} {
		if class, bound := listingBudget(listingSpec{query: q}); class != alborz.IMAPScan || bound != alborz.ScanTimeout {
			t.Errorf("%q is asked in class %d for %v, want the scan", q, class, bound)
		}
	}
}
