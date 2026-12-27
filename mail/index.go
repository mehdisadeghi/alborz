package mail

import (
	"bytes"
	"context"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"git.mehdix.org/alborz/internal/fts"
	"git.mehdix.org/alborz/search"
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

// indexPartCap bounds one part's text sample, as entityPartText does.
const indexPartCap = 128 << 10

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
	raw, _ := io.ReadAll(io.LimitReader(part.Body, indexPartCap+1))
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
