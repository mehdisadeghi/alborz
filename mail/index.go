package mail

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/fts"
	"git.mehdix.org/alborz/search"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message"
)

// indexReadMax bounds the part read for indexing; the index caps what it keeps.
const indexReadMax = 128 << 10

// searchIndex opens the account's index file under algo on first use. A file
// failure leaves that index off: search still works through the upstream server.
func (p *Mailboxes) searchIndex(account, algo string) *fts.Index {
	if algo == "" {
		algo = fts.DefaultAlgo
	}
	id := strings.ToLower(account) + "|" + algo
	p.indexMu.Lock()
	defer p.indexMu.Unlock()
	if ix := p.indexes[id]; ix != nil {
		return ix
	}
	ix, err := fts.Open(p.server.IndexDir(), p.server.LoginKey, account, algo)
	if err != nil {
		p.server.Logger().Printf("search index: %v", err)
		return nil
	}
	if p.indexes == nil {
		p.indexes = map[string]*fts.Index{}
	}
	p.indexes[id] = ix
	return ix
}

// partText reads the decoded text of a body part without consuming it. HTML is
// reduced to words with the same reader the text view uses; other types give none.
func partText(part *message.Entity) string {
	if part == nil || part.Body == nil {
		return ""
	}
	mimeType, _, err := part.Header.ContentType()
	if err != nil {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(part.Body, indexReadMax+1))
	// Put what was not read back, so the page still shows the whole part.
	part.Body = io.MultiReader(bytes.NewReader(raw), part.Body)
	if len(raw) == 0 {
		return ""
	}
	sample := raw
	if len(sample) > indexReadMax {
		sample = sample[:indexReadMax]
		// Do not hand the tokenizer a cut rune.
		for len(sample) > 0 {
			r, size := utf8.DecodeLastRune(sample)
			if r != utf8.RuneError || size != 1 {
				break
			}
			sample = sample[:len(sample)-1]
		}
	}
	switch {
	case strings.EqualFold(mimeType, "text/html"):
		if text, err := HTMLText(bytes.NewReader(sample)); err == nil {
			return text
		}
		return string(sample)
	case strings.EqualFold(mimeType, "text/plain"):
		return string(sample)
	}
	return ""
}

func messageDocument(account, mailbox string, validity uint32, msg *IMAPMessage, body string) search.Document {
	doc := search.Document{
		Account: account, Folder: mailbox, UIDValidity: validity,
		UID: uint32(msg.UID), Date: msg.Date(), Size: msg.RFC822Size,
		ListID: msg.ListID, Body: body,
		HasAttachment: msg.BodyStructure != nil && len(fileParts(msg.BodyStructure)) > 0,
	}
	if msg.Envelope != nil {
		doc.Subject = msg.Envelope.Subject
		doc.From = addressesText(msg.Envelope.From)
		doc.To = addressesText(msg.Envelope.To)
		doc.Cc = addressesText(msg.Envelope.Cc)
		doc.Bcc = addressesText(msg.Envelope.Bcc)
	}
	return doc
}

// indexOpened queues the message for the local index; it must never hold up or fail the message page.
func (p *Mailboxes) indexOpened(account, mailbox string, validity uint32, msg *IMAPMessage, part *message.Entity) {
	if p.server.Options.DisableIndex || validity == 0 || msg == nil || msg.UID == 0 {
		return
	}
	uid := msg.UID
	ix := p.searchIndex(account, fts.DefaultAlgo)
	if ix == nil {
		return
	}
	// Read the part here, not in the goroutine: it mutates part.Body, and the page reads it too.
	text := partText(part)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		doc := messageDocument(account, mailbox, validity, msg, text)
		doc.Append = true
		if err := ix.IndexMessage(ctx, doc); err != nil {
			p.server.Logger().Printf("%s: index %s/%d: %v", account, mailbox, uid, err)
		}
	}()
}

// messageText extracts the text of a whole RFC 5322 message, walking its
// multipart tree: plain text, HTML read as words, text/* parts and nested
// messages. Binary attachments are skipped here.
func messageText(r io.Reader) string {
	return entityText(r, 0)
}

func entityText(r io.Reader, depth int) string {
	if depth > 8 {
		return ""
	}
	e, err := message.Read(r)
	if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
		return ""
	}
	return entityPartText(e, depth)
}

func entityPartText(e *message.Entity, depth int) string {
	if e == nil || depth > 8 {
		return ""
	}
	if mr := e.MultipartReader(); mr != nil {
		var b strings.Builder
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				break
			}
			text := entityPartText(part, depth+1)
			if text == "" {
				continue
			}
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(text)
		}
		return b.String()
	}
	mediaType, _, err := e.Header.ContentType()
	if err != nil {
		return ""
	}
	mediaType = strings.ToLower(mediaType)
	switch {
	case mediaType == "text/html":
		raw, _ := io.ReadAll(io.LimitReader(e.Body, indexReadMax))
		if text, err := HTMLText(bytes.NewReader(raw)); err == nil {
			return text
		}
		return string(raw)
	case mediaType == "text/plain", strings.HasPrefix(mediaType, "text/"):
		raw, _ := io.ReadAll(io.LimitReader(e.Body, indexReadMax))
		return string(raw)
	case mediaType == "message/rfc822":
		return entityText(e.Body, depth+1)
	}
	return ""
}

const (
	// indexBatch bounds one background FETCH of full messages.
	indexBatch = 20
)

// indexAccount fills the local index for every folder of the account in the
// background. Completed folders are extended incrementally; interrupted builds
// resume from their stored cursor instead of starting over.
func (p *Mailboxes) indexAccount(s *alborz.Login, log *log.Logger) {
	ix := p.searchIndex(s.Username(), fts.DefaultAlgo)
	if ix == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-s.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	rail, err := p.Rail(s)
	if err != nil {
		log.Printf("index %s: list folders: %v", s.Username(), err)
		return
	}
	present := map[string]bool{}
	for i := range rail.Mailboxes {
		mbox := rail.Mailboxes[i]
		if mbox.IsInternal() || ctx.Err() != nil {
			continue
		}
		present[mbox.Name()] = true
		if err := p.indexFolder(ctx, s, ix, mbox.Name()); err != nil && ctx.Err() == nil {
			log.Printf("index %s/%s: %v", s.Username(), mbox.Name(), err)
		}
	}
	// Folders removed from the account leave no index behind.
	if names, err := ix.FolderNames(ctx, s.Username()); err == nil {
		for _, name := range names {
			if !present[name] {
				_ = ix.ForgetFolder(ctx, s.Username(), name)
			}
		}
	}
}

// indexFolder indexes a folder, re-checking the server before marking it
// complete: mail arriving during the fetch must not be hidden by a stale
// UIDNext snapshot. At most a few passes; arrivals keep arriving only rarely.
func (p *Mailboxes) indexFolder(ctx context.Context, s *alborz.Login, ix *fts.Index, folder string) error {
	for range 3 {
		stale, err := p.indexFolderOnce(ctx, s, ix, folder)
		if err != nil || !stale {
			return err
		}
	}
	return nil
}

// indexFolderOnce reports stale=true when the server moved during the fetch,
// in which case it has neither pruned nor marked the folder complete.
func (p *Mailboxes) indexFolderOnce(ctx context.Context, s *alborz.Login, ix *fts.Index, folder string) (bool, error) {
	user := s.Username()
	progress, err := ix.FolderProgress(ctx, user, folder)
	if err != nil {
		return false, err
	}
	var validity uint32
	var uidNext imap.UID
	var allUIDs []imap.UID
	err = s.DoIMAPWork(ctx, alborz.IMAPBackground, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
		sel, err := c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			return err
		}
		validity, uidNext = sel.UIDValidity, sel.UIDNext
		data, err := c.UIDSearch(&imap.SearchCriteria{}, &imap.SearchOptions{ReturnAll: true}).Wait()
		if err != nil {
			return err
		}
		allUIDs = data.AllUIDs()
		return nil
	})
	if err != nil {
		return false, err
	}
	slices.Sort(allUIDs)

	emptyComplete := progress.Complete && progress.Validity == validity && progress.Docs == 0 && progress.UIDNext > 1
	incremental := progress.Complete && progress.Validity == validity && progress.Current && !emptyComplete
	resume := !progress.Complete && progress.Current && progress.Validity == validity && progress.Cursor > 0
	start := imap.UID(1)
	switch {
	case incremental:
		if progress.UIDNext > 1 {
			start = imap.UID(progress.UIDNext)
		}
	case resume:
		start = imap.UID(progress.Cursor)
	default:
		if err := ix.ForgetFolder(ctx, user, folder); err != nil {
			return false, err
		}
	}
	work := make([]imap.UID, 0, len(allUIDs))
	for _, uid := range allUIDs {
		if !incremental && !resume || uid >= start {
			work = append(work, uid)
		}
	}

	indexed := 0
	for i := 0; i < len(work); i += indexBatch {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		batch := work[i:min(i+indexBatch, len(work))]
		var docs []search.Document
		err := s.DoIMAPWork(ctx, alborz.IMAPBackground, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
			if err := ensureMailboxSelected(c, folder); err != nil {
				return err
			}
			msgs, err := c.Fetch(imap.UIDSetNum(batch...), indexFetchOptions()).Collect()
			if err != nil {
				return err
			}
			if len(msgs) == 0 {
				return fmt.Errorf("index %s/%s: server returned no messages", user, folder)
			}
			for _, m := range msgs {
				raw := fullBody(m)
				if len(raw) == 0 {
					return fmt.Errorf("index %s/%s: no body for UID %d", user, folder, m.UID)
				}
				msg := &IMAPMessage{FetchMessageBuffer: m, Mailbox: folder}
				if h := rawHeader(raw); h != "" {
					if parsed, err := readHeaderBytes([]byte(h)); err == nil {
						msg.ListID = listID(parsed)
					}
				}
				docs = append(docs, messageDocument(user, folder, validity, msg, messageText(bytes.NewReader(raw))))
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if len(docs) > 0 {
			if err := ix.IndexMessages(ctx, docs); err != nil {
				return false, err
			}
			indexed += len(docs)
		}
		if !incremental {
			next := uint32(batch[len(batch)-1])
			if next < ^uint32(0) {
				next++
			}
			if err := ix.SetProgress(ctx, user, folder, validity, next); err != nil {
				return false, err
			}
		}
	}
	if incremental && len(work) > 0 && indexed == 0 {
		return false, fmt.Errorf("index %s/%s: no new messages indexed", user, folder)
	}

	// Fresh snapshot: prune and the complete marker must use what the
	// server holds now, not the snapshot taken before the fetch.
	var freshNext imap.UID
	var freshUIDs []imap.UID
	if err := s.DoIMAPWork(ctx, alborz.IMAPBackground, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
		sel, err := c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			return err
		}
		freshNext = sel.UIDNext
		data, err := c.UIDSearch(&imap.SearchCriteria{}, &imap.SearchOptions{ReturnAll: true}).Wait()
		if err != nil {
			return err
		}
		freshUIDs = data.AllUIDs()
		return nil
	}); err != nil {
		return false, err
	}
	slices.Sort(freshUIDs)
	if freshNext != uidNext || !slices.Equal(freshUIDs, allUIDs) {
		return true, nil
	}
	keep := make([]uint32, len(freshUIDs))
	for i, uid := range freshUIDs {
		keep[i] = uint32(uid)
	}
	if err := ix.Prune(ctx, user, folder, validity, keep); err != nil {
		return false, err
	}
	if err := ix.MarkComplete(ctx, user, folder, validity, uint32(freshNext)); err != nil {
		return false, err
	}
	return false, nil
}

func indexFetchOptions() *imap.FetchOptions {
	return &imap.FetchOptions{
		UID:           true,
		Envelope:      true,
		InternalDate:  true,
		RFC822Size:    true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		BodySection:   []*imap.FetchItemBodySection{{Peek: true}},
	}
}

func fullBody(m *imapclient.FetchMessageBuffer) []byte {
	for _, s := range m.BodySection {
		if s.Section == nil || (len(s.Section.Part) == 0 && len(s.Section.HeaderFields) == 0) {
			return s.Bytes
		}
	}
	if raw := m.FindBodySection(&imap.FetchItemBodySection{Peek: true}); raw != nil {
		return raw
	}
	return nil
}

func rawHeader(raw []byte) string {
	if head, _, ok := bytes.Cut(raw, []byte("\r\n\r\n")); ok {
		return string(head)
	}
	if head, _, ok := bytes.Cut(raw, []byte("\n\n")); ok {
		return string(head)
	}
	return ""
}

// nudgeIndex starts a background index pass, or marks another pass to run
// after the current one. A complete folder is extended from its last UIDNEXT;
// a new or changed folder is indexed from scratch.
func (p *Mailboxes) nudgeIndex(s *alborz.Login, log *log.Logger) {
	if p.server.Options.DisableIndex {
		return
	}
	user := s.Username()
	p.indexMu.Lock()
	if p.indexRunning[user] {
		if p.indexPending == nil {
			p.indexPending = map[string]bool{}
		}
		p.indexPending[user] = true
		p.indexMu.Unlock()
		return
	}
	if p.indexRunning == nil {
		p.indexRunning = map[string]bool{}
	}
	p.indexRunning[user] = true
	p.indexMu.Unlock()
	go func() {
		for {
			p.indexAccount(s, log)
			p.indexMu.Lock()
			if !p.indexPending[user] {
				delete(p.indexRunning, user)
				p.indexMu.Unlock()
				return
			}
			delete(p.indexPending, user)
			p.indexMu.Unlock()
		}
	}()
}
