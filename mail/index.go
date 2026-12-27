package mail

import (
	"bytes"
	"context"
	"io"
	"log"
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
	// indexFolderBudget is how long one folder backfill may run.
	indexFolderBudget = 5 * time.Minute
)

// indexAccount fills the local index for every folder of the account in the
// background. Folders already complete under their current UIDVALIDITY are
// skipped, so a reconnect only finishes what is left.
func (p *Mailboxes) indexAccount(s *alborz.Login, log *log.Logger) {
	ix := p.searchIndex(s.Username(), fts.DefaultAlgo)
	if ix == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), indexFolderBudget)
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
	for i := range rail.Mailboxes {
		mbox := rail.Mailboxes[i]
		if mbox.IsInternal() || ctx.Err() != nil {
			continue
		}
		if err := p.indexFolder(ctx, s, ix, mbox.Name()); err != nil && ctx.Err() == nil {
			log.Printf("index %s/%s: %v", s.Username(), mbox.Name(), err)
		}
	}
}

func (p *Mailboxes) indexFolder(ctx context.Context, s *alborz.Login, ix *fts.Index, folder string) error {
	user := s.Username()
	var validity uint32
	var uidNext imap.UID
	var uids []imap.UID
	err := s.DoIMAPWork(ctx, alborz.IMAPBackground, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
		sel, err := c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			return err
		}
		validity, uidNext = sel.UIDValidity, sel.UIDNext
		data, err := c.UIDSearch(&imap.SearchCriteria{}, &imap.SearchOptions{ReturnAll: true}).Wait()
		if err != nil {
			return err
		}
		uids = data.AllUIDs()
		return nil
	})
	if err != nil {
		return err
	}
	if have, complete, err := ix.FolderState(ctx, user, folder); err != nil {
		return err
	} else if complete && have == validity {
		return nil
	}
	if err := ix.ForgetFolder(ctx, user, folder); err != nil {
		return err
	}
	for start := 0; start < len(uids); start += indexBatch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		batch := uids[start:min(start+indexBatch, len(uids))]
		var docs []search.Document
		err := s.DoIMAPWork(ctx, alborz.IMAPBackground, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
			if err := ensureMailboxSelected(c, folder); err != nil {
				return err
			}
			msgs, err := c.Fetch(imap.UIDSetNum(batch...), indexFetchOptions()).Collect()
			if err != nil {
				return err
			}
			for _, m := range msgs {
				raw := fullBody(m)
				if len(raw) == 0 {
					continue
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
			return err
		}
		if len(docs) > 0 {
			if err := ix.IndexMessages(ctx, docs); err != nil {
				return err
			}
		}
	}
	return ix.MarkComplete(ctx, user, folder, validity, uint32(uidNext))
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
		if s.Section == nil || (len(s.Section.Part) == 0 && s.Section.Specifier == "" && len(s.Section.HeaderFields) == 0) {
			return s.Bytes
		}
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
