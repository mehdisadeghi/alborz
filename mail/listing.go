package mail

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/mail/imapsearch"
	"git.mehdix.org/alborz/search"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// mergedWindow is a merged folder's rows up to the page asked, merged as its
// mergedKey is the cache entry a merged folder's page is kept in. A folder asked into the merged inbox
// makes a different list, so it belongs in the key: the rows read for one ticked set are not the rows
// of the list without it.
func mergedKey(role string, spec listingSpec, settings *Settings) string {
	key := listingView("#"+role, spec.query, spec.view, spec.sortKey, spec.sortDir, spec.algo)
	if role == "INBOX" && len(settings.MergedIn) > 0 {
		key += "|join=" + strings.Join(settings.MergedIn, ",")
	}
	// Leaving a role out changes which accounts feed the merged folder,
	// so the key must name it, or a tick serves the list as held.
	if len(settings.Unmerged) > 0 {
		key += "|unmerged=" + strings.Join(settings.Unmerged, ",")
	}
	// A clicked thread is a different list of the same folder, so the key must name it,
	// or the thread page answers with the whole folder held under the plain view.
	if spec.thread != 0 {
		key = fmt.Sprintf("%s|thread=%d", key, spec.thread)
	}
	return key
}

// page is; found is false where every account answered without the folder.
// down are the accounts whose servers did not answer.
//
// The folders asked into the merged inbox are each account's own: the tick was placed on that
// account's rail, so the merge reads each login's settings, never one account's choice for another.
func (p *Mailboxes) mergedWindow(ctx context.Context, logins []*alborz.Login, role string, ask ListAsk, cacheable bool) (merged *listingEntry, found bool, down []string, err error) {
	spec := ask.spec("")
	class, bound := listingBudget(spec)
	// Every account that answered lacking the folder is a folder that is not there.
	var holding, silent atomic.Int32
	merged, down, err = p.gather(ctx, logins, spec, func(s *alborz.Login) (e *listingEntry, err error) {
		defer func() {
			if e != nil {
				holding.Add(1)
			}
			if err != nil {
				silent.Add(1)
			}
		}()
		user := s.Username()
		settings, err := LoadSettings(ctx, s.Store())
		// A silent server keeps its place, and the merge names it as not answering (ADR 1).
		var upstream alborz.UpstreamError
		if err != nil && !errors.As(err, &upstream) {
			return nil, err
		}
		if err != nil {
			settings = &Settings{}
		}
		key := mergedKey(role, spec, settings)
		size := ask.held(p.listings.heldSize(user, key))
		fields := mergeFetchOptions
		if size == ask.Page.Size {
			fields = listFetchOptions
		}
		fetch := func(c *imapclient.Client) (*listingEntry, error) {
			names, err := p.mergedFolders(c, user, role, settings)
			if err != nil || len(names) == 0 {
				return nil, err
			}
			var one *listingEntry
			for _, name := range names {
				e, err := p.fetchUnifiedAccount(c, user, name, spec, settings, size, fields, cacheable)
				if err != nil {
					return nil, err
				}
				if one == nil {
					one = e
				} else {
					one.absorb(e)
				}
			}
			return one, nil
		}
		if cacheable {
			return p.listing(ctx, s, key, size, spec, func(c *imapclient.Client) ([]string, error) {
				return p.mergedFolders(c, user, role, settings)
			}, fetch, true)
		}
		alborz.CacheTiming(ctx, "listing", false)
		return readOn(s, class, bound, fetch)(ctx)
	})
	if err != nil {
		return nil, false, nil, err
	}
	return merged, holding.Load() > 0 || silent.Load() > 0, down, nil
}

// mergedFolders are the folders one account's merged view reads: its folder for role, and the folders
// the reader has asked into the merged inbox. The order is the reader's, so the merge sees the same
// folders on every page.
func (p *Mailboxes) mergedFolders(c *imapclient.Client, user, role string, settings *Settings) ([]string, error) {
	folders, err := p.accountFolders(c, user)
	if err != nil {
		return nil, err
	}
	name := folders[role]
	if name == "" {
		return nil, nil
	}
	names := []string{name}
	if role != "INBOX" {
		return names, nil
	}
	for _, extra := range settings.MergedIn {
		if folder, ok := folders[extra]; ok && folder != name {
			names = append(names, folder)
		}
	}
	return names, nil
}

// Rounded up to a power of two so a walk through n pages refetches log n times (ADR 46).
func (ask ListAsk) held(have int) int {
	pages := 1
	for pages < ask.Page.Number+1 {
		pages *= 2
	}
	return max(pages*ask.Page.Size, have)
}

// A row that could not be fetched is left off rather than shown without its marks. The rows are filled
// into each account's own cache entry, the one its merged window was kept in, whose key counts the
// folders that account has asked into the merged inbox.
func (p *Mailboxes) wholePage(ctx context.Context, logins []*alborz.Login, role string, ask ListAsk, page []IMAPMessage, class alborz.IMAPClass, bound time.Duration) ([]IMAPMessage, []string, error) {
	spec := ask.spec("")
	// A row names the folder it was read from, which for a folder asked into the merged inbox is not the
	// role's, so the rows are asked in the folder each is in.
	missing := map[string]map[string][]imap.UID{}
	for _, m := range page {
		if m.BodyStructure == nil {
			if missing[m.Account] == nil {
				missing[m.Account] = map[string][]imap.UID{}
			}
			missing[m.Account][m.Mailbox] = append(missing[m.Account][m.Mailbox], m.UID)
		}
	}
	if len(missing) == 0 {
		return page, nil, nil
	}
	fetched, down, err := p.gather(ctx, logins, listingSpec{}, func(s *alborz.Login) (*listingEntry, error) {
		user, byFolder := s.Username(), missing[s.Username()]
		if len(byFolder) == 0 {
			return nil, nil
		}
		settings, err := LoadSettings(ctx, s.Store())
		var upstream alborz.UpstreamError
		if err != nil && !errors.As(err, &upstream) {
			return nil, err
		}
		if err != nil {
			settings = &Settings{}
		}
		key := mergedKey(role, spec, settings)
		var one *listingEntry
		for _, folder := range slices.Sorted(maps.Keys(byFolder)) {
			uids := byFolder[folder]
			whole, err := readOn(s, class, bound, func(c *imapclient.Client) (*listingEntry, error) {
				rows, err := fetchProjectedRows(c, folder, uids, rowsForUIDs(uids), listFetchOptions, "message list")
				if err != nil {
					return nil, err
				}
				for i := range rows {
					rows[i].Account = user
				}
				p.listings.fill(user, key, rows)
				return &listingEntry{msgs: rows}, nil
			})(ctx)
			if err != nil {
				return nil, err
			}
			if one == nil {
				one = whole
			} else {
				one.absorb(whole)
			}
		}
		return one, nil
	})
	if err != nil {
		return nil, nil, err
	}
	type row struct {
		account, mailbox string
		uid              imap.UID
	}
	whole := make(map[row]IMAPMessage, len(fetched.msgs))
	for _, m := range fetched.msgs {
		whole[row{m.Account, m.Mailbox, m.UID}] = m
	}
	rows := make([]IMAPMessage, 0, len(page))
	for _, m := range page {
		if m.BodyStructure == nil {
			var ok bool
			if m, ok = whole[row{m.Account, m.Mailbox, m.UID}]; !ok {
				continue
			}
		}
		rows = append(rows, m)
	}
	return rows, down, nil
}

// The page is cut from a merged window, which holds every row up to it.
func cutPage(merged *listingEntry, page alborz.Page) (alborz.Page, []IMAPMessage) {
	page = page.Within(merged.total)
	from, to := page.Rows(len(merged.msgs))
	return page, merged.msgs[from:to]
}

// A silent server costs its account's rows, not the page, and is named in down; only when nobody answers is it an error.
func (p *Mailboxes) gather(ctx context.Context, logins []*alborz.Login, spec listingSpec, read func(*alborz.Login) (*listingEntry, error)) (*listingEntry, []string, error) {
	var wg sync.WaitGroup
	// One span for the whole fan-out: the accounts are queried concurrently.
	imapStart := time.Now()
	errs := make([]error, len(logins))
	asked := func(i int, s *alborz.Login) *listingEntry {
		e, err := read(s)
		if errs[i] = err; err != nil || e == nil {
			return nil
		}
		return e
	}
	entries := make([]*listingEntry, len(logins))
	for i, s := range logins {
		wg.Go(func() {
			entries[i] = asked(i, s)
		})
	}
	wg.Wait()
	alborz.AddTiming(ctx, "imap", imapStart)
	// Absorbed in the accounts' order, so the stable sort keeps equal rows in place across requests.
	merged := &listingEntry{sortSupported: true}
	for _, e := range entries {
		if e != nil {
			merged.absorb(e)
		}
	}
	var down []string
	for i, err := range errs {
		var upstream alborz.UpstreamError
		switch {
		case err == nil:
		case errors.As(err, &upstream):
			p.server.Logger().Printf("merged view without %q: %v", logins[i].Username(), err)
			down = append(down, logins[i].Username())
		default:
			return nil, nil, err
		}
	}
	if len(down) == len(errs) {
		return nil, nil, errs[0]
	}
	slices.SortStableFunc(merged.msgs, unifiedLess(spec.sortKey, spec.reverse()))
	return merged, down, nil
}

func envOf(m IMAPMessage) *imap.Envelope {
	if m.FetchMessageBuffer == nil || m.Envelope == nil {
		return &imap.Envelope{}
	}
	return m.Envelope
}

func unifiedLess(sortKey string, reverse bool) func(a, b IMAPMessage) int {
	byDate := func(a, b IMAPMessage) int {
		return b.Date().Compare(a.Date())
	}
	withPins := func(less func(a, b IMAPMessage) int) func(a, b IMAPMessage) int {
		return func(a, b IMAPMessage) int {
			ap, bp := a.Pinned(), b.Pinned()
			if ap != bp {
				if ap {
					return -1
				}
				return 1
			}
			return less(a, b)
		}
	}
	size := func(m IMAPMessage) int64 {
		if m.FetchMessageBuffer == nil {
			return 0
		}
		return m.RFC822Size
	}
	var cmp func(a, b IMAPMessage) int
	switch sortKey {
	case "from":
		cmp = func(a, b IMAPMessage) int {
			return strings.Compare(strings.ToLower(envelopeName(envOf(a).From)), strings.ToLower(envelopeName(envOf(b).From)))
		}
	case "subject":
		cmp = func(a, b IMAPMessage) int {
			return strings.Compare(strings.ToLower(envOf(a).Subject), strings.ToLower(envOf(b).Subject))
		}
	case "size":
		cmp = func(a, b IMAPMessage) int {
			as, bs := size(a), size(b)
			switch {
			case as < bs:
				return -1
			case as > bs:
				return 1
			}
			return 0
		}
	case "account":
		cmp = func(a, b IMAPMessage) int {
			return strings.Compare(strings.ToLower(a.Account), strings.ToLower(b.Account))
		}
	case "starred":
		cmp = func(a, b IMAPMessage) int {
			af, bf := a.HasFlag(imap.FlagFlagged), b.HasFlag(imap.FlagFlagged)
			if af == bf {
				return 0
			}
			if af {
				return -1
			}
			return 1
		}
	default:
		if reverse {
			return withPins(func(a, b IMAPMessage) int { return byDate(a, b) })
		}
		return withPins(func(a, b IMAPMessage) int { return -byDate(a, b) })
	}
	return withPins(func(a, b IMAPMessage) int {
		c := cmp(a, b)
		if reverse {
			c = -c
		}
		if c != 0 {
			return c
		}
		return byDate(a, b)
	})
}

func (p *Mailboxes) fetchUnifiedAccount(c *imapclient.Client, user, folder string, spec listingSpec, settings *Settings, window int, fields rowFields, withSnap bool) (*listingEntry, error) {
	var snapCmd *imapclient.StatusCommand
	if withSnap {
		snapCmd = c.Status(folder, listingStatusOptions(c))
	}
	e, err := p.fetchRows(c, user, folder, spec, settings, alborz.Page{Size: window}, fields)
	if err != nil {
		return nil, err
	}
	for j := range e.msgs {
		e.msgs[j].Account = user
	}
	if snapCmd != nil {
		if st, err := snapCmd.Wait(); err == nil {
			e.snap = st
			e.snaps = map[string]*imap.StatusData{folder: st}
		}
	}
	return e, nil
}

// A search leaves junk and trash out until it is asked for them.
func Everywhere(query string) string {
	if query == "" {
		return ""
	}
	q := search.Parse(query)
	if _, everywhere := imapsearch.Scope(q); everywhere {
		return ""
	}
	return strings.TrimSpace(q.Without(imapsearch.In) + " " + imapsearch.In + ":" + imapsearch.Everywhere)
}

// ListAsk is the page of a list an address asks for, narrowed and ordered as it says.
type ListAsk struct {
	Page                   alborz.Page
	Query, View, Sort, Dir string
	// Algo names the search index the list is answered from; empty is the default one.
	Algo string
	// Thread is one conversation of a folder, asked for alone; zero for the whole folder.
	Thread imap.UID
}

func (ask ListAsk) spec(folder string) listingSpec {
	return listingSpec{mbox: folder, query: ask.Query, view: ask.View, sortKey: ask.Sort, sortDir: ask.Dir, algo: ask.Algo, thread: ask.Thread}
}

// Descending says the list runs from its last row: as asked, else as its order runs by default.
func (ask ListAsk) Descending() bool { return ask.spec("").reverse() }

// KnownSort says whether a list can be ordered by key.
func KnownSort(key string) bool {
	_, ok := sortKeys[key]
	return ok
}

// Listing is a page of a list as its page shows it.
type Listing struct {
	Rows  []IMAPMessage
	Page  alborz.Page
	Total int
	// HeadersOnly says a search's bare terms reached only the headers.
	HeadersOnly     bool
	SortSupported   bool
	ThreadAlgorithm imap.ThreadAlgorithm
	// Rail is the account's folders beside a folder's list; empty beside one spanning accounts.
	Rail Rail
}

func newListing(rows []IMAPMessage, page alborz.Page, total int, headersOnly, sortSupported bool) *Listing {
	return &Listing{Rows: rows, Page: page, Total: total, HeadersOnly: headersOnly, SortSupported: sortSupported}
}

// Folder is one page of a folder's list; cached lets it answer from what is held, and read ahead the
// bodies of its rows and the next page.
func (p *Mailboxes) Folder(ctx context.Context, login *alborz.Login, settings *Settings, folder string, ask ListAsk, cached, preferHTML bool) (*Listing, error) {
	spec := ask.spec(folder)
	key := listingView(folder, spec.query, spec.view, spec.sortKey, spec.sortDir, spec.algo)
	if spec.thread != 0 {
		key = fmt.Sprintf("%s%sthread=%d", key, listingSep, spec.thread)
	}
	key = listingPage(key, ask.Page.Number, ask.Page.Size)
	fetch := func(c *imapclient.Client) (*listingEntry, error) {
		return p.fetchListing(c, login.Username(), spec, settings, ask.Page)
	}
	e, err := p.listing(ctx, login, key, ask.Page.Size, spec,
		func(*imapclient.Client) ([]string, error) { return []string{folder}, nil }, fetch, cached)
	if err != nil {
		return nil, err
	}
	sb, msgs := p.railFor(login, folder, e.sb), e.msgs
	page := alborz.Page{Number: e.page, Size: e.perPage}
	// Bodies are fetched behind the page, so the next click asks the server nothing.
	if cached {
		p.prefetchBodies(login, preferHTML, folder, e.validity(), e.msgs)
		if spec.sortKey != SortThread && spec.thread == 0 && page.Window() < e.total {
			p.prefetchPage(login, settings, spec, alborz.Page{Number: page.Number + 1, Size: page.Size})
		}
	}
	trust := p.newDeliveryTrust(login, settings)
	for i := range msgs {
		msgs[i].Alias = trust.alias(&msgs[i])
	}
	l := newListing(msgs, page, e.total, e.headersOnly, e.sortSupported)
	l.ThreadAlgorithm, l.Rail = e.threadAlgorithm, sb
	return l, nil
}

// Merged is one page of a merged folder: a role's folder in every account, or a folder by name in the
// accounts that hold it. found is false where every account answered without it; down names the
// accounts whose servers did not answer.
func (p *Mailboxes) Merged(ctx context.Context, logins []*alborz.Login, role string, ask ListAsk, cached bool) (l *Listing, found bool, down []string, err error) {
	window, found, down, err := p.mergedWindow(ctx, logins, role, ask, cached)
	if err != nil || !found {
		return nil, found, down, err
	}
	spec := ask.spec("")
	class, bound := listingBudget(spec)
	page, cut := cutPage(window, ask.Page)
	rows, more, err := p.wholePage(ctx, logins, role, ask, cut, class, bound)
	if err != nil {
		return nil, true, down, err
	}
	return newListing(rows, page, window.total, window.headersOnly, window.sortSupported), true, append(down, more...), nil
}

// Search is one page of a search's rows, from every folder it spans; down names the accounts whose
// servers did not answer.
func (p *Mailboxes) Search(ctx context.Context, logins []*alborz.Login, settings *Settings, ask ListAsk) (*Listing, []string, error) {
	users := make([]string, len(logins))
	for i, s := range logins {
		users[i] = s.Username()
	}
	ctx, done := p.listings.supersede(ctx, users)
	defer done()
	window, down, err := p.searchWindow(ctx, logins, ask, settings)
	if errors.Is(context.Cause(ctx), alborz.ErrSuperseded) {
		return nil, nil, alborz.ErrSuperseded
	}
	if err != nil {
		return nil, nil, err
	}
	page, rows := cutPage(window, ask.Page)
	return newListing(rows, page, window.total, window.headersOnly, window.sortSupported), down, nil
}

// An order the server cannot sort by is no order at all here.
func (ask ListAsk) order() (sortKey string, reverse bool) {
	sortKey = ask.Sort
	if _, ok := sortKeys[sortKey]; !ok || sortKey == SortThread {
		return "", true
	}
	reverse = sortKeys[sortKey].descends
	if ask.Dir != "" {
		reverse = ask.Dir == "desc"
	}
	return sortKey, reverse
}

func (p *Mailboxes) fetchListing(c *imapclient.Client, user string, spec listingSpec, settings *Settings, page alborz.Page) (*listingEntry, error) {
	load, err := startSidebar(c, spec.mbox, spec.mbox, settings.Subscriptions)
	if err != nil {
		return nil, err
	}
	e, err := p.fetchRows(c, user, spec.mbox, spec, settings, page, listFetchOptions)
	if err != nil {
		return nil, err
	}
	if e.sb, err = load.finish(); err != nil {
		return nil, err
	}
	e.snap = e.sb.Active.StatusData
	return e, nil
}

func (p *Mailboxes) fetchRows(c *imapclient.Client, user, folder string, spec listingSpec, settings *Settings, page alborz.Page, fields rowFields) (*listingEntry, error) {
	e := &listingEntry{perPage: page.Size, sortSupported: c.Caps().Has(imap.CapSort), threadAlgorithm: ThreadAlgorithm(c)}
	// Each window is cut under the requested order, so the merge sees the true candidates.
	sortKey, reverse := spec.sortKey, spec.reverse()
	if sortKey == "account" {
		sortKey, reverse = "", true
	}
	var err error
	switch {
	case spec.thread != 0 && e.threadAlgorithm != "":
		e.msgs, err = oneThread(c, folder, e.threadAlgorithm, spec.thread)
		e.total = len(e.msgs)
	case spec.sortKey == SortThread && e.threadAlgorithm != "":
		e.headersOnly = spec.query != "" && !SearchesIndex(c, settings)
		if err = ensureMailboxSelected(c, folder); err != nil {
			return nil, err
		}
		criteria := listCriteria(c, settings, spec.query, spec.view)
		var o messageOrder
		o, err = p.listings.order(user, orderView(folder, spec.query, spec.view, SortThread, true, "", false), func() (messageOrder, error) {
			return threadOrder(c, e.threadAlgorithm, criteria)
		})
		if err == nil {
			e.total = len(o.starts)
			e.msgs, err = threadPage(c, folder, o, page)
		}
	case spec.query != "" || spec.view != "" || spec.sortKey != "account" && (spec.sortKey != "" || spec.sortDir != ""):
		var localUIDs []imap.UID
		var localSnippets map[imap.UID]string
		local := false
		if spec.query != "" && spec.view == "" && (sortKey == "" || sortKey == "date") {
			rank := spec.sortKey == "" && spec.sortDir == ""
			localUIDs, localSnippets, local = p.localSearchUIDs(user, folder, spec.query, spec.algo, rank, reverse)
		}
		if !local {
			e.headersOnly = spec.query != "" && !SearchesIndex(c, settings)
		}
		if err = ensureMailboxSelected(c, folder); err != nil {
			return nil, err
		}
		criteria := listCriteria(c, settings, spec.query, spec.view)
		var o messageOrder
		o, err = p.listings.order(user, orderView(folder, spec.query, spec.view, sortKey, reverse, spec.algo, spec.sortKey == "" && spec.sortDir == ""), func() (messageOrder, error) {
			if local {
				// The index already filtered these UIDs; do not apply header criteria again.
				return messageOrder{uids: pinFirstUIDs(c, &imap.SearchCriteria{}, localUIDs)}, nil
			}
			uids, err := viewOrder(c, search.Parse(spec.query), criteria, sortKey, reverse)
			if err != nil {
				return messageOrder{}, err
			}
			return messageOrder{uids: pinFirstUIDs(c, criteria, uids)}, nil
		})
		if err == nil {
			e.total = len(o.uids)
			e.msgs, err = orderedPage(c, folder, o.uids, page, fields)
			if err == nil && local {
				for i := range e.msgs {
					e.msgs[i].Snippet = localSnippets[e.msgs[i].UID]
				}
			}
		}
	default:
		e.msgs, e.total, err = listMessages(c, folder, page, fields)
	}
	if err != nil {
		return nil, err
	}
	e.page = page.Within(e.total).Number
	return e, nil
}

// TextQuery is the query widened to the whole message, when the search reached headers only.
func TextQuery(query string, headersOnly bool) string {
	if !headersOnly {
		return ""
	}
	return imapsearch.Widened(search.Parse(query))
}

// Outgoing says a folder holds what the reader wrote, so its rows name recipients.
func Outgoing(mailboxes []MailboxInfo, name string) bool {
	role := folderRole(mailboxes, name)
	return role == "sent" || role == "drafts"
}

func folderRole(mailboxes []MailboxInfo, name string) string {
	for i := range mailboxes {
		if mailboxes[i].Name() == name {
			return mailboxes[i].Role()
		}
	}
	return ""
}

func searchFolders(mailboxes []MailboxInfo, q search.Query) []string {
	named, everywhere := imapsearch.Scope(q)
	excluded := imapsearch.Excluded(q)
	var out []string
	for i := range mailboxes {
		mbox := &mailboxes[i]
		if mbox.IsInternal() || slices.ContainsFunc(excluded, func(name string) bool { return folderNamed(mbox, name) }) {
			continue
		}
		role := mbox.Role()
		switch {
		case named != "":
			if !folderNamed(mbox, named) {
				continue
			}
		case !everywhere && (role == "junk" || role == "trash"):
			continue
		}
		out = append(out, mbox.Name())
	}
	return out
}

func folderNamed(mbox *MailboxInfo, named string) bool {
	role := mbox.Role()
	last := mbox.Name()[strings.LastIndex(mbox.Name(), string(mbox.Delim))+1:]
	named = search.Fold(named)
	return named == role || named == search.Fold(mbox.Name()) || named == search.Fold(last) || (role == "junk" && named == "spam")
}

// searchWindow is a search's rows up to the page asked, from every folder it spans, merged as its page is.
func (p *Mailboxes) searchWindow(ctx context.Context, logins []*alborz.Login, ask ListAsk, settings *Settings) (*listingEntry, []string, error) {
	spec := ask.spec("")
	q := search.Parse(spec.query)
	return p.gather(ctx, logins, spec, func(s *alborz.Login) (*listingEntry, error) {
		sb, err := p.Rail(s)
		if err != nil {
			return nil, err
		}
		// One turn per folder, so the account's other pages are served between them.
		found := &listingEntry{sortSupported: true}
		for _, folder := range searchFolders(sb.Mailboxes, q) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// A folder's window is held like a page: stale while revalidating, so a
			// repeat search answers from what is held instead of re-fetching every row.
			// The key names the search, not the folder page: a window fetched wide
			// for a search is not a page, and a page's snapshot is not a window's.
			key := listingPage(listingView("search:"+folder, spec.query, spec.view, spec.sortKey, spec.sortDir, spec.algo), ask.Page.Number, ask.Page.Window())
			e, err := p.listing(ctx, s, key, ask.Page.Window(), spec,
				func(*imapclient.Client) ([]string, error) { return []string{folder}, nil },
				func(c *imapclient.Client) (*listingEntry, error) {
					return p.fetchUnifiedAccount(c, s.Username(), folder, spec, settings, ask.Page.Window(), listFetchOptions, true)
				}, true)
			if err != nil {
				return nil, err
			}
			found.absorb(e)
		}
		return found, nil
	})
}

// heldFields are the headers a held row answers a key from; a bare term is asked of them all, as the
// server asks a search that reaches only the headers.
var heldFields = map[string]func(env *imap.Envelope) string{
	"from":    func(env *imap.Envelope) string { return addressesText(env.From) },
	"to":      func(env *imap.Envelope) string { return addressesText(env.To) },
	"cc":      func(env *imap.Envelope) string { return addressesText(env.Cc) },
	"subject": func(env *imap.Envelope) string { return env.Subject },
}

func addressesText(list []imap.Address) string {
	var b strings.Builder
	for _, a := range list {
		fmt.Fprintf(&b, "%s <%s>\n", a.Name, a.Addr())
	}
	return b.String()
}

// Held is up to limit rows, newest first, of the accounts' mail alborz holds from the lists it has read,
// that the query finds in their headers. Junk and trash are left out, as a search leaves them. ok is
// false when the query asks what a row's headers cannot tell.
func (p *Mailboxes) Held(logins []*alborz.Login, q search.Query, limit int) (rows []IMAPMessage, ok bool) {
	for _, term := range q {
		if _, known := heldFields[term.Key]; term.Key != "" && !known {
			return nil, false
		}
	}
	users := make(map[string]bool, len(logins))
	for _, s := range logins {
		users[s.Username()] = true
	}
	for _, m := range p.listings.held(users) {
		if m.Envelope != nil && heldMatches(q, m.Envelope) {
			rows = append(rows, m)
		}
	}
	slices.SortStableFunc(rows, unifiedLess("", true))
	return rows[:min(limit, len(rows))], true
}

func heldMatches(q search.Query, env *imap.Envelope) bool {
	for _, term := range q {
		var text string
		if read := heldFields[term.Key]; read != nil {
			text = read(env)
		} else {
			for _, key := range []string{"from", "to", "cc", "subject"} {
				text += heldFields[key](env) + "\n"
			}
		}
		if strings.Contains(search.Fold(text), search.Fold(term.Value)) == term.Not {
			return false
		}
	}
	return true
}
