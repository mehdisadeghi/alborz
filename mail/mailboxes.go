package mail

import (
	"context"
	"errors"
	"sync"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/fts"
	"git.mehdix.org/alborz/internal/kv"
	"git.mehdix.org/alborz/internal/memo"
	"github.com/emersion/go-imap/v2"
)

// Mailboxes is mail read and written for the accounts signed in: what it keeps of their lists and
// bodies, and the watchers that keep it in step.
type Mailboxes struct {
	server          *alborz.Server
	listings        *listingCache
	bodies          *bodyCache
	accountSidebars *memo.Memo[Rail]
	unifiedFolders  *memo.Memo[map[string]string]
	senderBooks     *memo.Memo[*senderBook]
	authServGuesses *memo.Memo[string]
	contacts        *memo.Memo[map[string]bool]
	wkd             *wkdCache
	watchers        sync.Map
	sendStoreOnce   sync.Once
	sendStore       kv.DB
	sendStoreErr    error
	indexes         map[string]*fts.Index
	indexMu         sync.Mutex
	indexRunning    map[string]bool
	indexPending    map[string]bool
	sendMu          sync.Mutex
	sendActive      map[string]bool
	// NewMail is told of mail arriving in an account's INBOX, named by the newest message's UID.
	NewMail func(account string, validity uint32, newest imap.UID)
	// ContactAddresses are the addresses in the account's address books, and apart those only
	// Previous recipients holds; nil leaves Junk alone (ADR 106).
	ContactAddresses func(ctx context.Context, s *alborz.Login) (contacts, recipients []string, err error)
}

// New keeps mail for the server, for as long as its options say.
func New(s *alborz.Server) *Mailboxes {
	o := s.Options
	bodies := newBodyCache(o.CacheFor(bodyKeepFor))
	sidebars := memo.NewBackground[Rail](o.CacheFor(listingFreshFor))
	p := &Mailboxes{
		server:          s,
		listings:        newListingCache(o.CacheFor(listingKeepFor), sidebars, bodies),
		bodies:          bodies,
		accountSidebars: sidebars,
		unifiedFolders:  memo.New[map[string]string](o.CacheFor(unifiedFoldersTTL)),
		// Indexes, not cached answers: they stay with caching off.
		senderBooks:     memo.New[*senderBook](senderBookTTL),
		authServGuesses: memo.New[string](authSampleTTL),
		contacts:        memo.New[map[string]bool](contactAddressesTTL),
		wkd:             newWKDCache(o.CacheFor(wkdKeepFor)),
	}
	// Shutdown closes every index handle still open.
	s.OnClose = append(s.OnClose, func() error {
		p.indexMu.Lock()
		defer p.indexMu.Unlock()
		var err error
		for id, ix := range p.indexes {
			delete(p.indexes, id)
			if cerr := ix.Close(); cerr != nil {
				err = errors.Join(err, cerr)
			}
		}
		return err
	})
	return p
}
