package mail

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"mime"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"git.mehdix.org/alborz"
	"github.com/alborzmail/go-itip/imip"
	"github.com/emersion/go-ical"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
	"github.com/emersion/go-message/textproto"
	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"jaytaylor.com/html2text"
)

// Shown is a message on its page as the other features see it: they read Message and fill what they
// offer beside it (web.Extend).
type Shown struct {
	Message *IMAPMessage
	// Filled by calendars and contacts, nil where they have nothing: the scheduling request this
	// message carries, the share it announces, where an invitation or an attached file can be filed,
	// and the stored copy a withdrawal can drop.
	Invitation      any
	ShareOffer      any
	InviteCalendars any
	ImportCalendars any
	ImportBooks     any
	InviteFiled     string
	// Contact is what "Add to contacts" offers; nil where no address book takes a card.
	Contact *ContactOffer
	// ContactOf maps an address, lowercased, to the card that holds it, so a header names a
	// contact and links to them.
	ContactOf map[string]ContactCard
}

// ListShown is a page of rows mail hands its features as it draws them: contacts names
// known people there, so a row reads as the reader names them.
type ListShown struct {
	Messages []IMAPMessage
	// ContactOf maps an address, as given and lowercased, to the card that holds it. A row links
	// the wire's name to the card, and shows the card's name only where the wire carried none.
	ContactOf map[string]ContactCard
}

// ContactCard is where a contact's card is shown and reached.
type ContactCard struct {
	Name, URL string
}

// ContactOffer is the message's addresses and the address books one can be added to.
type ContactOffer struct {
	Addresses []*mail.Address
	Books     any
	// QuickAddress is a sender not yet in a normal address book, and QuickBook
	// is the one-click destination (account|path); empty when no button is offered.
	QuickAddress string
	QuickBook    string
}

// StreamMessage hands write the whole message as the server sends it, on a connection of its own.
func StreamMessage(ctx context.Context, login *alborz.Login, mboxName string, uid imap.UID, write func(*imap.Envelope, imap.LiteralReader) error) error {
	return login.DoIMAPTransfer(ctx, func(c *imapclient.Client) error {
		env, err := fetchEnvelope(c, mboxName, uid)
		if err != nil {
			return err
		}
		whole := &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}
		return streamSection(c, uid, whole, func(lit imap.LiteralReader) error {
			return write(env, lit)
		})
	})
}

func fetchEnvelope(c *imapclient.Client, mboxName string, uid imap.UID) (*imap.Envelope, error) {
	if err := ensureMailboxSelected(c, mboxName); err != nil {
		return nil, err
	}
	msg, err := fetchOne(c, uid, &imap.FetchOptions{UID: true, Envelope: true})
	if err != nil {
		return nil, err
	}
	return msg.Envelope, nil
}

// ZipAttachments writes a message's attachments as a zip archive into what open gives once the message reads.
func ZipAttachments(ctx context.Context, login *alborz.Login, mboxName string, uid imap.UID, open func(*imap.Envelope) io.Writer) error {
	return StreamMessage(ctx, login, mboxName, uid, func(env *imap.Envelope, lit imap.LiteralReader) error {
		entity, err := message.Read(lit)
		if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
			return err
		}
		archive := zip.NewWriter(open(env))
		if err := writeAttachments(archive, entity, map[string]int{}, ""); err != nil {
			archive.Close()
			return err
		}
		return archive.Close()
	})
}

func singlePart(c *imapclient.Client, mboxName string, uid imap.UID, partPath []int) (*imap.BodyStructureSinglePart, error) {
	msg, err := fetchExtendedMessage(c, mboxName, uid)
	if err != nil {
		return nil, err
	}
	var part *imap.BodyStructureSinglePart
	msg.BodyStructure.Walk(func(p []int, bs imap.BodyStructure) bool {
		if single, ok := bs.(*imap.BodyStructureSinglePart); ok && slices.Equal(p, partPath) {
			part = single
		}
		return part == nil
	})
	if part == nil {
		return nil, alborz.NotFound("notfound.part", fmt.Sprint(uid))
	}
	return part, nil
}

func fetchExtendedMessage(c *imapclient.Client, mboxName string, uid imap.UID) (*imapclient.FetchMessageBuffer, error) {
	if err := ensureMailboxSelected(c, mboxName); err != nil {
		return nil, err
	}
	return fetchOne(c, uid, &imap.FetchOptions{UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}})
}

// StreamPart hands write one part, decoded, the name to save it as, and its length where the server
// knows it, else -1.
func StreamPart(ctx context.Context, login *alborz.Login, mboxName string, uid imap.UID, partPath []int, write func(part *imap.BodyStructureSinglePart, name string, size int64, body io.Reader) error) error {
	return login.DoIMAPTransfer(ctx, func(c *imapclient.Client) error {
		part, err := singlePart(c, mboxName, uid, partPath)
		if err != nil {
			return err
		}
		// BINARY (RFC 3516) has the server decode the part, and so know its length.
		options := &imap.FetchOptions{UID: true}
		binary := c.Caps().Has(imap.CapBinary)
		if binary {
			options.BinarySection = []*imap.FetchItemBinarySection{{Part: partPath}}
		} else {
			options.BodySection = []*imap.FetchItemBodySection{{Part: partPath}}
		}
		name := zipEntryName(newIMAPPartNode(nil, partPath, part).Filename, strings.ToLower(part.MediaType()), map[string]int{})
		return streamSection(c, uid, options, func(lit imap.LiteralReader) error {
			if binary {
				return write(part, name, lit.Size(), lit)
			}
			return write(part, name, -1, transferDecoded(part.Encoding, lit))
		})
	})
}

// HTMLText reads HTML as words. html2text keeps only the breaks of <br> and <pre>, so a line break a
// style keeps (white-space: pre, pre-wrap, pre-line, break-spaces), as the HTML view shows it, is
// made a <br> first.
func HTMLText(r io.Reader) (string, error) {
	doc, err := nethtml.Parse(r)
	if err != nil {
		return "", err
	}
	keepStyledBreaks(doc, false)
	return html2text.FromHTMLNode(doc, html2text.Options{})
}

var whiteSpaceStyle = regexp.MustCompile(`(?i)white-space\s*:\s*([a-z-]+)`)

// keepStyledBreaks turns the line breaks of text under a white-space style that keeps them into <br>.
func keepStyledBreaks(n *nethtml.Node, keep bool) {
	switch n.DataAtom {
	case atom.Pre, atom.Script, atom.Style, atom.Textarea:
		return
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, "style") {
			// The last declaration wins.
			if m := whiteSpaceStyle.FindAllStringSubmatch(a.Val, -1); m != nil {
				switch strings.ToLower(m[len(m)-1][1]) {
				case "pre", "pre-wrap", "pre-line", "break-spaces":
					keep = true
				default:
					keep = false
				}
			}
		}
	}
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == nethtml.TextNode && keep && strings.Contains(c.Data, "\n") {
			for i, line := range strings.Split(c.Data, "\n") {
				if i > 0 {
					n.InsertBefore(&nethtml.Node{Type: nethtml.ElementNode, Data: "br", DataAtom: atom.Br}, c)
				}
				n.InsertBefore(&nethtml.Node{Type: nethtml.TextNode, Data: line}, c)
			}
			n.RemoveChild(c)
		} else {
			keepStyledBreaks(c, keep)
		}
		c = next
	}
}

func htmlAsText(part *message.Entity) (*message.Entity, error) {
	text, err := HTMLText(part.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read the HTML as text: %v", err)
	}
	var header textproto.Header
	header.Set("Content-Type", "text/plain; charset=utf-8")
	return message.New(message.Header{Header: header}, strings.NewReader(text))
}

// linkPartMax bounds the HTML read for links, whatever the part holds.
const linkPartMax = 5 << 20

// anchorClaims reads the links of the HTML part. A cut part yields the links
// it holds, which is what a reader sees too.
func anchorClaims(body io.Reader) []AnchorClaim {
	if body == nil {
		return nil
	}
	// The cap bounds what a message's links may cost the memory; past it,
	// the links a reader reaches are read another day.
	doc, err := nethtml.Parse(io.LimitReader(body, linkPartMax))
	if err != nil {
		return nil
	}
	var out []AnchorClaim
	var walk func(*nethtml.Node)
	walk = func(n *nethtml.Node) {
		if n.Type == nethtml.ElementNode && n.Data == "a" {
			for _, attr := range n.Attr {
				if attr.Key == "href" && linkHost(attr.Val) != "" {
					var words strings.Builder
					collectWords(&words, n)
					out = append(out, AnchorClaim{Text: words.String(), Href: attr.Val})
					break
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func collectWords(words *strings.Builder, n *nethtml.Node) {
	if n.Type == nethtml.TextNode {
		words.WriteString(n.Data)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		collectWords(words, c)
	}
}

// joinedHTML is the HTML pieces make whole; a piece that did not decode whole marks msg Damaged.
func joinedHTML(c *imapclient.Client, msg *IMAPMessage, pieces []IMAPPartNode) (*message.Entity, error) {
	if err := ensureMailboxSelected(c, msg.Mailbox); err != nil {
		return nil, err
	}
	options := &imap.FetchOptions{}
	for _, p := range pieces {
		if p.MIMEType == "text/html" {
			options.BodySection = append(options.BodySection,
				&imap.FetchItemBodySection{Peek: true, Part: p.Path, Specifier: imap.PartSpecifierMIME},
				&imap.FetchItemBodySection{Peek: true, Part: p.Path, Partial: &imap.SectionPartial{Size: partReadMax}})
		}
	}
	fetched, err := fetchOne(c, msg.UID, options)
	if err != nil {
		return nil, err
	}
	var joined bytes.Buffer
	sections := options.BodySection
	for _, p := range pieces {
		if p.MIMEType != "text/html" {
			fmt.Fprintf(&joined, `<p><img src="part:%s" alt="%s"></p>`, p.PathString(), html.EscapeString(p.Filename))
			continue
		}
		headerBuf, bodyBuf := fetched.FindBodySection(sections[0]), fetched.FindBodySection(sections[1])
		sections = sections[2:]
		if headerBuf == nil || bodyBuf == nil {
			return nil, fmt.Errorf("server didn't return HTML piece %v", p.PathString())
		}
		h, err := readHeaderBytes(headerBuf)
		if err != nil {
			return nil, err
		}
		piece, damaged := readPart(h, bodyBuf, &p, p.Cut())
		if damaged != nil {
			msg.Damaged = damaged
		}
		if _, err := io.Copy(&joined, piece.Body); err != nil {
			return nil, err
		}
	}
	var h message.Header
	h.SetContentType("text/html", map[string]string{"charset": "utf-8"})
	return message.New(h, &joined)
}

func writeAttachments(archive *zip.Writer, e *message.Entity, taken map[string]int, parent string) error {
	mediaType, typeParams, _ := e.Header.ContentType()
	if mr := e.MultipartReader(); mr != nil {
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				return nil
			}
			// A part in an encoding go-message lacks is stored as its bytes.
			if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				return err
			}
			if err := writeAttachments(archive, part, taken, strings.TrimPrefix(mediaType, "multipart/")); err != nil {
				return err
			}
		}
	}
	disposition, params, _ := e.Header.ContentDisposition()
	filename := params["filename"]
	if filename == "" {
		filename = typeParams["name"]
	}
	if !attached(mediaType, disposition, filename, e.Header.Get("Content-Id"), parent) {
		return nil
	}
	if filename == "" && strings.EqualFold(mediaType, "message/rfc822") {
		// Only the header is read for the name; what it took is put back in front.
		var head bytes.Buffer
		inner, err := textproto.ReadHeader(bufio.NewReader(io.TeeReader(e.Body, &head)))
		if err == nil {
			h := mail.Header{Header: message.Header{Header: inner}}
			subject, _ := h.Subject()
			filename = attachmentName(subject)
		}
		e.Body = io.MultiReader(&head, e.Body)
	}
	w, err := archive.Create(zipEntryName(filename, mediaType, taken))
	if err != nil {
		return err
	}
	_, err = io.Copy(w, e.Body)
	return err
}

func zipEntryName(filename, mediaType string, taken map[string]int) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r < 0x20, r == '\\', r == '/', r == 0x7f:
			return -1
		}
		return r
	}, filename)
	if name == "" {
		name = "part"
		if exts, err := mime.ExtensionsByType(mediaType); err == nil && len(exts) > 0 {
			name += exts[0]
		}
	}
	taken[name]++
	if n := taken[name]; n > 1 {
		ext := path.Ext(name)
		name = fmt.Sprintf("%s %d%s", strings.TrimSuffix(name, ext), n, ext)
	}
	return name
}

// unsubscribeMail is what compose takes to leave a list by mail; nil where the list takes none.
func unsubscribeMail(settings *Settings, trust deliveryTrust, msg *IMAPMessage) url.Values {
	q := Mailto(msg.ListUnsubscribe)
	if q == nil {
		return nil
	}
	// The request leaves from the account the list wrote to, not the browser's active one.
	q.Set("account", trust.owner(msg))
	if msg.Envelope != nil {
		if from := writeAs(settings, trust, msg, msg.Envelope.To, msg.Envelope.Cc); from != "" {
			q.Set("from", from)
		}
	}
	return q
}

// PartAt hands read one part of a message as it arrives, in UTF-8 where its charset is known.
func PartAt(ctx context.Context, login *alborz.Login, mboxName string, uid imap.UID, partPath []int, read func(io.Reader) error) error {
	return StreamPart(ctx, login, mboxName, uid, partPath, func(part *imap.BodyStructureSinglePart, _ string, _ int64, body io.Reader) error {
		// An unknown charset leaves the part as its bytes, as the download does.
		if r, err := charset.Reader(part.Params["charset"], body); err == nil {
			body = r
		}
		return read(body)
	})
}

// CalendarPartAt reads the scheduling message of one mail, and the part it is.
func CalendarPartAt(ctx context.Context, login *alborz.Login, mboxName string, uid imap.UID) (*ical.Calendar, string, error) {
	var msg *IMAPMessage
	if err := login.DoIMAPContext(ctx, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
		buf, err := fetchExtendedMessage(c, mboxName, uid)
		if err != nil {
			return err
		}
		msg = &IMAPMessage{FetchMessageBuffer: buf, Mailbox: mboxName}
		return nil
	}); err != nil {
		return nil, "", err
	}
	return CalendarPart(ctx, login, msg, mboxName, uid)
}

// CalendarUnreadError is a message whose calendar does not read as a scheduling message alborz handles.
type CalendarUnreadError struct{ Err error }

func (e *CalendarUnreadError) Error() string { return e.Err.Error() }

func (e *CalendarUnreadError) Unwrap() error { return e.Err }

// CalendarPart reads the scheduling message of a fetched mail; nil for none.
func CalendarPart(ctx context.Context, login *alborz.Login, msg *IMAPMessage, mboxName string, uid imap.UID) (*ical.Calendar, string, error) {
	part := invitationPart(msg)
	if part == nil || part.Cut() {
		return nil, "", nil
	}
	var cal *ical.Calendar
	err := login.DoIMAPContext(ctx, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
		if err := ensureMailboxSelected(c, mboxName); err != nil {
			return err
		}
		msg, err := fetchOne(c, uid, partFetchOptions(part.Path, true))
		if err != nil {
			return err
		}
		_, entity, err := messagePart(msg, mboxName, uid, part.Path, true)
		if err != nil {
			return err
		}
		cals, err := imip.Read(entity)
		if len(cals) > 0 {
			cal = cals[0]
		}
		if err != nil {
			return &CalendarUnreadError{err}
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return cal, part.PathString(), nil
}

func sentFolder(mailboxes []MailboxInfo) string {
	for i := range mailboxes {
		if mailboxes[i].Role() == "sent" {
			return mailboxes[i].Name()
		}
	}
	return ""
}

// ReadAsk asks for one message as its page shows it.
type ReadAsk struct {
	Login *alborz.Login
	// Logins are the accounts signed in: each one's senders tell an imitation.
	Logins   []*alborz.Login
	Settings *Settings
	Mailbox  string
	UID      imap.UID
	// Part is the Part asked for, nil for the one the rows open; named says the address named one.
	Part       []int
	Named      bool
	List       ListAsk
	PreferHTML bool
	// Deferrable says the browser runs the page's script, so the place and the thread can follow the page.
	Deferrable bool
	// Merged says the list the message was opened from spans accounts or folders, and is read back elsewhere.
	Merged bool
}

// Opened is a message read for its page, from what is held where it can be.
type Opened struct {
	Message         *IMAPMessage
	Part            *message.Entity
	PartPath        []int
	Rail            Rail
	PermanentFlags  []imap.Flag
	AuthResults     *AuthResults
	InReplyTo       *ThreadNeighbour
	Answers         []ThreadNeighbour
	ThreadAlgorithm imap.ThreadAlgorithm
	Place           Place
	// DeferContext says the place and the thread are left for the page to ask for.
	DeferContext bool
	Warnings     []Indicator
	Mark         Grade
	// DeliveredTo is the alias the message reached where To and Cc do not name it; ForwardedBy the
	// mailbox that passed it on, proved by our server's SPF check.
	DeliveredTo, ForwardedBy string
	// Unsubscribe is the mail that leaves the list, where it takes one.
	Unsubscribe url.Values
	// held says the body came from the prefetch, under the folder's validity.
	held     bool
	validity uint32
}

// otherAlternative names the message's other top-level alternative part when the
// requested part is one of text or HTML, and nil otherwise.
func otherAlternative(msg *IMAPMessage, partPath []int) []int {
	if hp := msg.HTMLPart(); hp != nil && slices.Equal(hp.Path, partPath) {
		if tp := msg.TextPart(); tp != nil && !slices.Equal(tp.Path, partPath) {
			return tp.Path
		}
		return nil
	}
	if tp := msg.TextPart(); tp != nil && slices.Equal(tp.Path, partPath) {
		if hp := msg.HTMLPart(); hp != nil && !slices.Equal(hp.Path, partPath) {
			return hp.Path
		}
	}
	return nil
}

// Read reads a message for its page, from what is held where it can; MarkRead marks it read.
func (p *Mailboxes) Read(ctx context.Context, r ReadAsk) (*Opened, error) {
	// Read before the message's IMAP work: it may sample the inbox, and the login lock is not reentrant.
	trusted := p.TrustedAuthServ(r.Login, r.Settings)
	partPath := r.Part
	cached, place, placed := p.cachedPlace(r.Login.Username(), r.Mailbox, r.UID, r.List)
	// The identity a held place answers to: the same inputs the listing lookup
	// above cut its view from, and the page size it was cut at.
	sortKey, _ := r.List.order()
	placeKey := listingView(r.Mailbox, r.List.Query, r.List.View, sortKey, r.List.Dir, r.List.Algo) +
		"|" + strconv.Itoa(r.List.Page.Size)
	// A list across accounts or folders is read back through its own pages, not this folder's order.
	if r.Merged {
		place, placed = Place{}, true
	}
	// A link naming no part opens the part the rows would link to; the cached row knows it without a fetch.
	if !r.Named && cached != nil {
		if row := cached.row(r.UID); row != nil {
			if preferred := row.PreferredPart(r.PreferHTML); preferred != nil && len(preferred.Path) > 0 {
				partPath = preferred.Path
			}
		}
	}
	held := p.bodies.current(r.Login.Username(), r.Mailbox, r.UID, partPath)
	var heldPlace *Place
	var heldThread *threadHeld
	if held != nil {
		heldPlace, heldThread = p.bodies.context(held, placeKey)
	}
	if held != nil && len(partPath) == 0 {
		partPath = held.part
	}
	alborz.CacheTiming(ctx, "body", held != nil)
	var (
		sb              Rail
		msg             *IMAPMessage
		part            *message.Entity
		htmlPart        *message.Entity
		permanentFlags  []imap.Flag
		authResults     *AuthResults
		inReplyTo       *ThreadNeighbour
		answers         []ThreadNeighbour
		threadAlgorithm imap.ThreadAlgorithm
		validity        uint32
		err             error
	)
	// A flag change evicts the listing but not the held body, so the sidebar may load below. The rail
	// as last read serves where one is held: reading it again would cost a LIST and a STATUS per folder.
	if cached != nil {
		sb = cached.sb
	} else if held != nil || p.accountSidebars.Held(r.Login.Username()) {
		sb, err = p.Rail(r.Login)
		if err != nil {
			return nil, err
		}
		sb = sb.Clone()
		sb.Active = sb.Statuses[r.Mailbox]
	}
	if held != nil {
		if msg, part, err = messagePart(held.parts[partKey(partPath)], r.Mailbox, r.UID, partPath, true); err != nil {
			return nil, err
		}
		permanentFlags = held.permanent
		validity = held.validity
		authResults = readAuthResults(messageRootHeader(msg), trusted)
		if heldPlace != nil && !r.Merged {
			place, placed = *heldPlace, true
		}
		if heldThread != nil {
			inReplyTo, answers = heldThread.inReplyTo, heldThread.answers
			threadAlgorithm = heldThread.algorithm
		}
	}
	sent := sentFolder(sb.Mailboxes)
	needsThread := func() bool {
		return msg != nil && msg.Envelope != nil && (len(msg.Envelope.InReplyTo) > 0 || msg.References != "" || (sent != "" && r.Mailbox == sent))
	}
	// Left to the page, the place and the thread take a queue turn of their own instead of holding the body up.
	// What a held body already carries is not left: it asks nothing.
	deferContext := func() bool {
		return r.Deferrable && (!placed || r.Merged)
	}
	deferred := held != nil && sb.Active != nil && deferContext()
	if cached != nil {
		threadAlgorithm = cached.threadAlgorithm
	}
	// A fetch made for this open holds both alternatives, so the other tab asks nothing.
	var bodyToken uint64
	if held == nil {
		bodyToken = p.bodies.claim(bodyKey{r.Login.Username(), r.Mailbox, p.mailboxValidity(r.Login.Username(), r.Mailbox), r.UID}, partPath)
	}
	if held == nil || sb.Active == nil || (!deferred && !placed) || (heldThread == nil && needsThread()) {
		err = r.Login.DoIMAPContext(ctx, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
			var load *sidebarLoad
			var err error
			if sb.Active == nil {
				if load, err = startSidebar(c, r.Mailbox, r.Mailbox, r.Settings.Subscriptions); err != nil {
					return err
				}
				sent = sentFolder(load.sb.Mailboxes)
			}
			if held == nil {
				if err := ensureMailboxSelected(c, r.Mailbox); err != nil {
					return err
				}
				raw, err := fetchOne(c, r.UID, partFetchOptionsUpTo(partPath, partReadMax))
				if err != nil {
					return err
				}
				if msg, part, err = messagePart(raw, r.Mailbox, r.UID, partPath, true); err != nil {
					return err
				}
				validity = p.mailboxValidity(r.Login.Username(), r.Mailbox)
				if validity == 0 {
					if st, serr := c.Status(r.Mailbox, &imap.StatusOptions{UIDValidity: true}).Wait(); serr == nil {
						validity = st.UIDValidity
					}
				}
				if validity != 0 {
					p.mailboxIdentified(r.Login.Username(), r.Mailbox, validity)
				}
				// The other alternative, fetched in this turn and held with this one,
				// so the tab it opens asks the server nothing. The HTML part's links
				// ride the same fetch when it is the sibling.
				sibling := otherAlternative(msg, partPath)
				heldSibling := false
				if sibling != nil {
					bound := int64(partReadMax)
					if hp := msg.HTMLPart(); hp != nil && slices.Equal(hp.Path, sibling) && hp.Size <= linkPartMax {
						bound = linkPartMax
					}
					sibRaw, serr := fetchOne(c, r.UID, partFetchOptionsUpTo(sibling, bound))
					if serr == nil {
						if _, sibPart, perr := messagePart(sibRaw, r.Mailbox, r.UID, sibling, true); perr == nil {
							if hp := msg.HTMLPart(); hp != nil && slices.Equal(hp.Path, sibling) {
								htmlPart = sibPart
							}
							if bodyToken != 0 {
								p.bodies.put(r.Login.Username(), r.Mailbox, validity, bodyToken, &cachedBody{
									parts: map[string]*imapclient.FetchMessageBuffer{partKey(partPath): raw, partKey(sibling): sibRaw},
									part:  partPath, permanent: c.Mailbox().PermanentFlags})
								heldSibling = true
							}
						}
					}
				}
				if bodyToken != 0 && !heldSibling {
					p.bodies.put(r.Login.Username(), r.Mailbox, validity, bodyToken, &cachedBody{
						parts: map[string]*imapclient.FetchMessageBuffer{partKey(partPath): raw}, part: partPath, permanent: c.Mailbox().PermanentFlags})
				}
				if hp := msg.HTMLPart(); hp != nil && !slices.Equal(hp.Path, partPath) && hp.Size <= linkPartMax && htmlPart == nil {
					if _, h, herr := fetchMessagePartUpTo(c, r.Mailbox, r.UID, hp.Path, linkPartMax); herr != nil {
						htmlPart = nil // The page shows its part; the links are only missed.
					} else {
						htmlPart = h
					}
				}
				permanentFlags = c.Mailbox().PermanentFlags
				// Read elsewhere: the listing learns it. Unread stays so until MarkRead.
				if msg.HasFlag(imap.FlagSeen) {
					p.messageRead(r.Login.Username(), r.Mailbox, r.UID)
				}
			}
			threadAlgorithm = ThreadAlgorithm(c)
			deferred = deferContext()
			if !placed {
				if place, err = p.placeInList(c, r.Login.Username(), r.Settings, r.Mailbox, r.UID, r.List); err != nil {
					return err
				}
				if validity != 0 {
					p.bodies.place(r.Login.Username(), r.Mailbox, validity, r.UID, placeKey, place)
				}
			}
			// The thread is server-rendered on first paint, not left to the page.
			inReplyTo, answers = readThread(p.server.Logger(), c, r.Mailbox, sent, msg)
			if validity != 0 {
				p.bodies.thread(r.Login.Username(), r.Mailbox, validity, r.UID, &threadHeld{
					inReplyTo: inReplyTo, answers: answers, algorithm: threadAlgorithm})
			}
			if held == nil {
				authResults = readAuthResults(messageRootHeader(msg), trusted)
			}
			if load != nil {
				sb, err = load.finish()
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	// The held body carries only the part its row opens; the HTML part's links
	// are fetched bounded, so a prefetched plain alternative still warns. A
	// held HTML part answers the same question without the server.
	if held != nil {
		if hp := msg.HTMLPart(); hp != nil && htmlPart == nil && !slices.Equal(hp.Path, partPath) && hp.Size <= linkPartMax {
			if buf, ok := held.parts[partKey(hp.Path)]; ok {
				if _, hpPart, err := messagePart(buf, r.Mailbox, r.UID, hp.Path, true); err == nil {
					htmlPart = hpPart
				}
			} else {
				_ = r.Login.DoIMAPContext(ctx, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
					_, htmlPart, _ = fetchMessagePartUpTo(c, r.Mailbox, r.UID, hp.Path, linkPartMax)
					return nil
				})
			}
		}
	}
	// A message in Junk is told the same: what happened is for every folder.
	var indicators []Indicator
	{
		evidence := &Evidence{
			Header:  messageRootHeader(msg),
			Trusted: trusted,
			Auth:    authResults,
			From:    envelopeSender(msg.Envelope),
			Known:   p.knownTo(r.Logins),
		}
		if msg.Envelope != nil {
			evidence.Subject = msg.Envelope.Subject
		}
		if evidence.From != "" {
			evidence.Name = msg.Envelope.From[0].Name
			// Every signed-in account's inbox is asked: an imitation may reach a different address.
			for _, s := range r.Logins {
				if book := p.senderBookFor(s); book != nil && evidence.Named == nil {
					evidence.Named = book.named(evidence.Name, evidence.From)
				}
			}
		}
		if msg.HTMLPart() != nil {
			if htmlPart != nil {
				evidence.Anchors = anchorClaims(htmlPart.Body)
			} else if slices.Equal(msg.HTMLPart().Path, partPath) {
				// The page renders this same entity; its body is read once
				// and poured back, and the link parser drinks from its own cup.
				raw, rerr := io.ReadAll(part.Body)
				part.Body = bytes.NewReader(raw)
				if rerr == nil {
					evidence.Anchors = anchorClaims(bytes.NewReader(raw))
				}
			}
		}
		indicators = Indicators(evidence)
	}
	var warnings []Indicator
	mark := Mark(indicators, msg.NotJunk())
	if mark != Fact {
		warnings = Warnings(indicators)
	}
	trust := p.newDeliveryTrust(r.Login, r.Settings)
	// The alias shows only where To and Cc do not already name it.
	deliveredTo := trust.alias(msg)
	if msg.Envelope != nil && addressed(deliveredTo, msg.Envelope.To, msg.Envelope.Cc) {
		deliveredTo = ""
	}
	opened := &Opened{Message: msg, Part: part, PartPath: partPath, Rail: sb, PermanentFlags: permanentFlags,
		AuthResults: authResults, InReplyTo: inReplyTo, Answers: answers,
		ThreadAlgorithm: threadAlgorithm, Place: place, DeferContext: deferred, Warnings: warnings, Mark: mark,
		DeliveredTo: deliveredTo, ForwardedBy: ForwardedBy(msg.rootHeader, trusted, msg.ListID),
		Unsubscribe: unsubscribeMail(r.Settings, trust, msg)}
	if held != nil {
		opened.held, opened.validity = true, held.validity
	}
	p.indexOpened(r.Login.Username(), r.Mailbox, validity, msg, part)
	return opened, nil
}

// MarkRead stores \Seen on an opened message, called once its page has the body it shows, so a
// fetch that failed leaves it unread. A held body answers without waiting on the server.
func (p *Mailboxes) MarkRead(ctx context.Context, s *alborz.Login, o *Opened) error {
	msg := o.Message
	// Some servers announce only \* (RFC 9051 7.1); a peek leaves nothing else to set \Seen.
	settable := slices.ContainsFunc(o.PermanentFlags, func(f imap.Flag) bool { return f == imap.FlagSeen || f == imap.FlagWildcard })
	if msg.HasFlag(imap.FlagSeen) || !settable {
		return nil
	}
	if o.held {
		p.markHeldSeen(s, msg.Mailbox, msg.UID, o.validity)
		return nil
	}
	return s.DoIMAPContext(ctx, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
		if err := storeFlags(c, msg.Mailbox, imap.UIDSetNum(msg.UID), imap.StoreFlagsAdd, []imap.Flag{imap.FlagSeen}); err != nil {
			return err
		}
		p.messageRead(s.Username(), msg.Mailbox, msg.UID)
		return nil
	})
}

// Body is the part a message's page shows: the HTML its pieces make whole, and read as words where
// asText asks it of an HTML part; asText says whether it was.
func Body(ctx context.Context, login *alborz.Login, msg *IMAPMessage, part *message.Entity, path []int, asText bool) (*message.Entity, bool, error) {
	mimeType, _, err := part.Header.ContentType()
	if err != nil {
		return nil, false, fmt.Errorf("failed to parse part Content-Type: %v", err)
	}
	if pieces := msg.HTMLPieces(path); pieces != nil {
		err := login.DoIMAPContext(ctx, alborz.RoundTripTimeout, func(c *imapclient.Client) error {
			var err error
			part, err = joinedHTML(c, msg, pieces)
			return err
		})
		if err != nil {
			return nil, false, err
		}
	}
	asText = asText && strings.EqualFold(mimeType, "text/html")
	if asText {
		if part, err = htmlAsText(part); err != nil {
			return nil, false, err
		}
	}
	return part, asText, nil
}
