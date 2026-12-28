package mail

import (
	"context"
	"slices"
	"time"

	"git.mehdix.org/alborz/search"
	"github.com/emersion/go-imap/v2"
)

// localSearchUIDs answers a folder's query from the local index when the folder
// was fully backfilled under its current UIDVALIDITY. ok is false when the
// caller must ask the upstream server (unindexed folder, unsupported key, or
// index unavailable). algo names the index file the answer comes from; rank
// keeps BM25 relevance order, otherwise UIDs are in arrival order, newest first
// unless reversed.
func (p *Mailboxes) localSearchUIDs(user, folder, query, algo string, rank, reverse bool) (uids []imap.UID, snippets map[imap.UID]string, ok bool) {
	if p.server.Options.DisableIndex {
		return nil, nil, false
	}
	ix := p.searchIndex(user, algo)
	if ix == nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	progress, err := ix.FolderProgress(ctx, user, folder)
	if err != nil || !progress.Complete || !progress.Current || (progress.Docs == 0 && progress.UIDNext > 1) {
		return nil, nil, false
	}
	hits, err := ix.Search(ctx, user, search.Parse(query))
	if err != nil {
		return nil, nil, false
	}
	snippets = map[imap.UID]string{}
	var matched []imap.UID
	for _, h := range hits {
		if h.Folder != folder {
			continue
		}
		uid := imap.UID(h.UID)
		matched = append(matched, uid)
		if h.Snippet != "" {
			snippets[uid] = h.Snippet
		}
	}
	if len(matched) == 0 {
		// The index is complete: it answers "no matches" itself.
		return nil, nil, true
	}
	if rank {
		return matched, snippets, true
	}
	slices.Sort(matched)
	if reverse {
		slices.Reverse(matched)
	}
	return matched, snippets, true
}
