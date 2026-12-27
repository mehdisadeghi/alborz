package mail

import (
	"context"
	"slices"
	"time"

	"git.mehdix.org/alborz/internal/fts"
	"git.mehdix.org/alborz/search"
	"github.com/emersion/go-imap/v2"
)

// localSearchUIDs answers a folder's query from the local index when the folder
// was fully backfilled under its current UIDVALIDITY. ok is false when the
// caller must ask the upstream server (unindexed folder, unsupported key, or
// index unavailable).
func (p *Mailboxes) localSearchUIDs(user, folder, query string, reverse bool) (uids []imap.UID, ok bool) {
	if p.server.Options.DisableIndex {
		return nil, false
	}
	ix := p.searchIndex(user, fts.DefaultAlgo)
	if ix == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, complete, err := ix.FolderState(ctx, user, folder); err != nil || !complete {
		return nil, false
	}
	hits, err := ix.Search(ctx, user, search.Parse(query))
	if err != nil {
		return nil, false
	}
	uids = make([]imap.UID, 0, len(hits))
	for _, h := range hits {
		if h.Folder == folder {
			uids = append(uids, imap.UID(h.UID))
		}
	}
	if len(uids) == 0 {
		// The index is complete: it answers "no matches" itself.
		return nil, true
	}
	// Match the server's default arrival order: newest UID first, unless reversed.
	slices.Sort(uids)
	if reverse {
		slices.Reverse(uids)
	}
	return uids, true
}
