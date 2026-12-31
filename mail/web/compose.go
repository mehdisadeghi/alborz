package web

import (
	"cmp"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/lang"
	"git.mehdix.org/alborz/mail"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message"
)

// AttachedMessage names a whole message the form carries across a round trip.
type AttachedMessage struct {
	Ref  string
	Name string
}

type ComposeRenderData struct {
	IMAPBaseRenderData
	Message *mail.OutgoingMessage
	// Attached are whole messages carried as message/rfc822 parts.
	Attached []AttachedMessage
	// Identities offered in the From dropdown, one entry per account.
	Identities []AccountIdentities
	// FromAccount is the account the form is written as.
	FromAccount string
	// Signatures the account holds, and the one under the message now.
	Signatures     []SignatureChoice
	Signature      string
	PoolSignatures bool
	// Suggestions are addresses the recipient fields offer.
	Suggestions []string
	// Back is the local page the form was opened from, where Cancel returns.
	Back string
	// LocalImage matches the images the editor may keep: those alborz holds (ADR 40).
	LocalImage string
}

// AccountIdentities lists the addresses an account may send as, the account itself implied.
type AccountIdentities struct {
	Account   string
	Addresses []string
}

func (p *plugin) composeRenderData(ctx *web.Context, base *IMAPBaseRenderData, msg *mail.OutgoingMessage, signature string) *ComposeRenderData {
	return &ComposeRenderData{
		IMAPBaseRenderData: *base,
		Message:            msg,
		Attached:           attachedList(msg),
		Identities:         composeIdentities(ctx, msg.From),
		FromAccount:        fromAccount(ctx),
		Signature:          signature,
		PoolSignatures:     ctx.Profile().Writing.PoolSignatures,
		Suggestions:        suggestions(ctx),
		Back:               ctx.NextOr(ctx.URL("mail.mailbox", "INBOX")),
		LocalImage:         p.images.String(),
	}
}

func (p *plugin) renderCompose(ctx *web.Context, status int, base *IMAPBaseRenderData, msg *mail.OutgoingMessage, settings *mail.Settings, signature, refusal string) error {
	base.WithTitle(ctx.T("aside.compose")).Refused(refusal)
	data := p.composeRenderData(ctx, base, msg, signature)
	var err error
	data.Signatures, err = composeSignatures(ctx, settings)
	if err != nil {
		return err
	}
	if ctx.Request().Method == http.MethodGet && signature != "" && ctx.Profile().Writing.PoolSignatures {
		data.Signature = signatureValue(ctx.Login.Username(), signature)
	}
	return ctx.Render(status, "mail/compose", data)
}

// fromAccount is the account the form's From names, the request's when it names none.
func fromAccount(ctx *web.Context) string {
	account, _ := mail.SplitIdentityChoice(ctx.FormValue("from_account"))
	return cmp.Or(account, ctx.Login.Username())
}

// The address written as is offered even when no account lists it, so the dropdown can select it.
func composeIdentities(ctx *web.Context, writtenAs string) []AccountIdentities {
	var out []AccountIdentities
	own := -1
	for _, s := range ctx.Logins() {
		entry := AccountIdentities{Account: s.Username()}
		if settings, err := mail.LoadSettings(ctx.Request().Context(), s.Store()); err == nil {
			entry.Addresses = settings.Identities
		}
		if s == ctx.Login {
			own = len(out)
		}
		out = append(out, entry)
	}
	offered := slices.ContainsFunc(out, func(a AccountIdentities) bool { return a.offers(writtenAs) })
	if own >= 0 && writtenAs != "" && !offered {
		out[own].Addresses = append(out[own].Addresses, writtenAs)
	}
	return out
}

func (a AccountIdentities) offers(address string) bool {
	want := mail.BareAddress(address)
	if strings.EqualFold(want, a.Account) {
		return true
	}
	return slices.ContainsFunc(a.Addresses, func(identity string) bool {
		return strings.EqualFold(want, mail.BareAddress(identity))
	})
}

// attachedField carries "mailbox/uid" refs, re-fetched when the form comes back.
const attachedField = "attached_messages"

func parseAttachedRef(s string) (mail.MessagePath, error) {
	mailbox, uid, ok := strings.CutLast(s, "/")
	if !ok {
		return mail.MessagePath{}, fmt.Errorf("bad attached message %q", s)
	}
	var p mail.MessagePath
	var err error
	p.Mailbox, p.UID, err = mail.ParseMessageRef(mailbox, uid)
	return p, err
}

// SelectedFrom is the From option the form opens on; only an exact "account" or "account|identity" value selects one.
func (d *ComposeRenderData) SelectedFrom() string {
	fallback := d.FromAccount
	want := mail.BareAddress(d.Message.From)
	if want == "" {
		return fallback
	}
	// An identity two accounts list is the one's the form is written as.
	groups := d.Identities
	if i := slices.IndexFunc(groups, func(g AccountIdentities) bool { return g.Account == fallback }); i >= 0 && groups[i].offers(want) {
		groups = groups[i : i+1]
	}
	for _, group := range groups {
		if strings.EqualFold(want, group.Account) {
			return group.Account
		}
		for _, identity := range group.Addresses {
			if strings.EqualFold(want, mail.BareAddress(identity)) {
				return group.Account + "|" + identity
			}
		}
	}
	return fallback
}

// Uploads are the files the form had taken before it was sent back.
func (d *ComposeRenderData) Uploads() []*mail.FormAttachment {
	var out []*mail.FormAttachment
	for _, att := range d.Message.Attachments {
		if a, ok := att.(*mail.FormAttachment); ok && a.ID != "" {
			out = append(out, a)
		}
	}
	return out
}

func (d *ComposeRenderData) PartAttachments() []*mail.IMAPAttachment {
	var out []*mail.IMAPAttachment
	for _, att := range d.Message.Attachments {
		if a, ok := att.(*mail.IMAPAttachment); ok {
			out = append(out, a)
		}
	}
	return out
}

func attachedList(msg *mail.OutgoingMessage) []AttachedMessage {
	var out []AttachedMessage
	for _, att := range msg.Attachments {
		if m, ok := att.(*mail.MessageAttachment); ok {
			out = append(out, AttachedMessage{Ref: attachedRef(m.Path), Name: m.Name})
		}
	}
	return out
}

func attachedRef(p mail.MessagePath) string {
	return fmt.Sprintf("%s/%v", p.Mailbox, p.UID)
}

// msgIDBad is every character that would end a Message-ID early or split the header: the angle
// brackets, a space, and any control character. msgID strips them; msgIDShape rejects them.
func msgIDBad(r rune) bool { return r == '<' || r == '>' || r == ' ' || unicode.IsControl(r) }

// msgID cleans a Message-ID read from a received message for reuse in a header.
func msgID(id string) string {
	return strings.Map(func(r rune) rune {
		if msgIDBad(r) {
			return -1
		}
		return r
	}, id)
}

// msgIDShape reports whether s is one angle-bracketed Message-ID with nothing inside that could end
// it or split the header.
func msgIDShape(s string) bool {
	return len(s) > 2 && s[0] == '<' && s[len(s)-1] == '>' && !strings.ContainsFunc(s[1:len(s)-1], msgIDBad)
}

// The form shows only names; the send fetches the messages.

// The sender is the From account; the draft and the answered message stay on the request's account.
func (p *plugin) submitCompose(ctx *web.Context, sender *alborz.Login, msg *mail.OutgoingMessage, options *mail.ComposeOptions) error {
	sent, sentUID, to, err := p.Submit(ctx.Request().Context(), ctx.Login, sender, msg, options)
	if errors.Is(err, mail.ErrSendUncertain) {
		ctx.Logger().Printf("send outcome uncertain: %v", err)
		return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeWarning, Text: ctx.T("notice.senduncertain")}, sentTo(ctx))
	}
	if errors.Is(err, mail.ErrSendAlreadyAccepted) {
		return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeDone, Text: ctx.T("notice.sent")}, sentTo(ctx))
	}
	if errors.Is(err, mail.ErrSendFollowupUnknown) {
		return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeWarning, Text: ctx.T("notice.sentfollowup")}, sentTo(ctx))
	}
	acceptedWithIssues := errors.Is(err, mail.ErrSendAccepted)
	if acceptedWithIssues {
		ctx.Logger().Printf("after sending: %v", err)
	}
	if _, ok := err.(alborz.AuthError); ok {
		return web.NewError(http.StatusForbidden, err)
	}
	if err != nil && !acceptedWithIssues {
		return err
	}
	// The message has left: what a feature does with that is not the send's to fail.
	for _, sent := range ctx.Server.OnSent {
		if err := sent(ctx, sender, to); err != nil {
			ctx.Logger().Printf("after sending: %v", err)
		}
	}

	notice := web.Notice{Kind: web.NoticeDone, Text: ctx.T("notice.sent")}
	if acceptedWithIssues {
		notice.Kind, notice.Text = web.NoticeWarning, ctx.T("notice.sentfollowup")
	}
	if sent != nil && sentUID != 0 {
		// The Sent copy may be outside the reader's scope, so the link names its account.
		view := web.AccountURL(ctx.Path("mail.message", sent.Name(), sentUID), sender.Username())
		notice.Actions = []*web.NoticeAction{{Label: ctx.T("notice.view"), Path: view}}
	}
	return ctx.NotifyRedirect(notice, sentTo(ctx))
}

// sentTo is where a sent message leaves the reader: the page compose was opened from, or, for a
// message's page, the list that message was opened from, since sending settles the answer.
func sentTo(ctx *web.Context) string {
	back := ctx.NextOr("")
	if back == "" {
		return ctx.URL("mail.mailbox", "INBOX")
	}
	u, err := url.Parse(back)
	if err != nil {
		return back
	}
	if route, values, _ := ctx.Server.Match(u); route == "mail.message" {
		if list := web.ReturnOf(back); list != "" {
			return list
		}
		return web.AccountURL(ctx.Path("mail.mailbox", values["mbox"]), u.Query().Get("account"))
	}
	return back
}

func (p *plugin) handleCompose(ctx *web.Context, msg *mail.OutgoingMessage, options *mail.ComposeOptions) error {
	ibase, err := p.newIMAPBaseRenderData(ctx, web.NewBaseRenderData(ctx))
	if err != nil {
		return err
	}

	settings, err := mail.LoadSettings(ctx.Request().Context(), ctx.Login.Store())
	if err != nil {
		return err
	}
	msg.Mailer = mail.Mailer()

	if msg.From == "" && strings.ContainsRune(ctx.Login.Username(), '@') {
		msg.From = mail.FromAddress(settings, ctx.Login.Username())
	}

	if ctx.Request().Method == http.MethodPost {
		formParams, err := ctx.FormParams()
		if err != nil {
			return fmt.Errorf("failed to parse form: %v", err)
		}
		_, saveAsDraft := formParams["save_as_draft"]
		// An autosave saves the same draft without a notice: one saved in the background would meet the
		// reader on whatever page they open next, away from the act.
		_, autosave := formParams["autosave"]
		// Discard leaves the page and deletes the draft: the one being edited, and the autosave's copy.
		_, discard := formParams["discard"]

		// SMTP, Sent and settings follow the From account; the draft, the answered message and attachments stay on the request's.
		sender := ctx.Login
		account, identity := mail.SplitIdentityChoice(ctx.FormValue("from_account"))
		if account != "" && account != sender.Username() {
			sender = ctx.LoginFor(account)
			if sender == nil {
				return web.NewError(http.StatusBadRequest, "not signed in to that account")
			}
		}
		settings, err := mail.LoadSettings(ctx.Request().Context(), sender.Store())
		if err != nil {
			return err
		}
		render := func(status int, signature, errText string) error {
			return p.renderCompose(ctx, status, ibase, msg, settings, signature, errText)
		}
		// A server's refusal comes back on the form; uploads stay with the session until the message has left.
		var uploads []string
		unparsed := false
		submit := func(f func() error) error {
			err := f()
			if errors.Is(err, mail.ErrSentMailboxMissing) {
				return render(http.StatusServiceUnavailable, ctx.FormValue("signature"), ctx.T("form.sentmissing"))
			}
			// Only what went before the message left comes back here, so the form is kept to send again.
			if down, ok := errors.AsType[alborz.UpstreamError](err); ok {
				return render(http.StatusBadGateway, ctx.FormValue("signature"), ctx.Unanswered(down))
			}
			if no, ok := errors.AsType[mail.Refused](err); ok {
				return render(http.StatusUnprocessableEntity, ctx.FormValue("signature"), fmt.Sprintf(ctx.T(no.Key), no.Err))
			}
			if err == nil {
				for _, id := range uploads {
					if a := ctx.PopAttachment(id); a != nil {
						a.Close()
					}
				}
			}
			return err
		}
		msg.From = mail.FromAddress(settings, sender.Username())
		// No Sender header: an identity is the same person, not a different transmitter (RFC 5322 3.6.2).
		if identity != "" && slices.Contains(settings.Identities, identity) {
			msg.From = identity
		}
		for _, field := range []struct {
			name string
			into *[]string
		}{{"to", &msg.To}, {"cc", &msg.Cc}, {"bcc", &msg.Bcc}, {"reply_to", &msg.ReplyTo}} {
			typed := ctx.FormValue(field.name)
			addresses, err := mail.ParseAddressList(typed)
			if err != nil {
				// Refused once the rest of the form is read, so the form comes back whole.
				unparsed, addresses = true, []string{typed}
			}
			*field.into = addresses
		}
		msg.Subject = ctx.FormValue("subject")
		msg.Text = ctx.FormValue("text")
		// The text is derived from the HTML so the plain part and the draft agree.
		if msg.HTML = mail.ComposedHTML(p.composed, ctx.FormValue("html")); msg.HTML != "" {
			msg.Text = mail.ComposedText(msg.HTML)
		}

		// Read at send, never from a page flag, which a tab opened earlier can lose.
		msg.SendHTML = msg.HTML == "" && !ctx.Profile().Writing.NoDirectionPart && lang.HasRTL(msg.Text)
		if msg.SendHTML && options.InReplyTo != nil {
			toList := false
			if id, err := mail.MessageListID(ctx.Request().Context(), ctx.Login, *options.InReplyTo); err != nil {
				// Unknown counts as a list: plain text to a person is the smaller harm.
				ctx.Logger().Printf("list check for reply: %v", err)
				toList = true
			} else {
				toList = id != ""
			}
			msg.SendHTML = !toList
		}
		msg.InReplyTo = ctx.FormValue("in_reply_to")
		if msg.InReplyTo != "" {
			for id := range strings.SplitSeq(msg.InReplyTo, ",") {
				if !msgIDShape(strings.TrimSpace(id)) {
					return web.NewError(http.StatusBadRequest, "in_reply_to is not a message id")
				}
			}
		}
		msg.MessageID = ctx.FormValue("message_id")
		if msg.MessageID != "" && !msgIDShape(msg.MessageID) {
			return web.NewError(http.StatusBadRequest, "message_id is not a message id")
		}
		if msg.MessageID == "" {
			// The page carries the id so a draft saved twice stays one message.
			msg.MessageID = mail.NewMessageID()
		}

		form, err := ctx.MultipartForm()
		if err != nil {
			return fmt.Errorf("failed to get multipart form: %v", err)
		}

		var attached []mail.MessagePath
		for _, s := range form.Value[attachedField] {
			p, err := parseAttachedRef(s)
			if err != nil {
				return web.NewError(http.StatusBadRequest, err)
			}
			attached = append(attached, p)
		}
		if err := mail.AttachMessages(ctx.Request().Context(), ctx.Login, msg, attached); err != nil {
			return err
		}
		options.Attached = attached

		var original *mail.MessagePath
		if options.Draft != nil {
			original = options.Draft
		} else if options.Forward != nil {
			original = options.Forward
		}
		if original != nil {
			for _, s := range form.Value["prev_attachments"] {
				path, err := mail.ParsePartPath(s)
				if err != nil {
					return fmt.Errorf("failed to parse original attachment path: %v", err)
				}

				if err := mail.AttachPart(ctx.Request().Context(), ctx.Login, msg, *original, path); err != nil {
					return err
				}
			}
		} else if len(form.Value["prev_attachments"]) > 0 {
			return fmt.Errorf("previous attachments specified but no original message available")
		}

		// The uploads the form holds and still ticks, those the script added, and the files the form carried
		// itself, which the session takes too so that a refused form comes back with them.
		ids := form.Value["upload"]
		for id := range strings.SplitSeq(ctx.FormValue("attachment-uuids"), ",") {
			if id != "" {
				ids = append(ids, id)
			}
		}
		err = putAttachments(ctx, form.File["attachments"], func(id string) { ids = append(ids, id) })
		delete(form.File, "attachments")
		for _, id := range ids {
			attachment := ctx.PeekAttachment(id)
			if attachment == nil {
				// A form posted again after a send took its uploads away names an upload the
				// session no longer holds. The form comes back to be filled again, not a failure page.
				return render(http.StatusUnprocessableEntity, ctx.FormValue("signature"), ctx.T("attach.gone"))
			}
			msg.Attachments = append(msg.Attachments, formAttachment(attachment, id))
			uploads = append(uploads, id)
		}
		if err == web.ErrAttachmentCacheSize {
			return render(http.StatusUnprocessableEntity, ctx.FormValue("signature"), ctx.T("attach.toolarge"))
		} else if err != nil {
			return err
		}
		if unparsed {
			return render(http.StatusUnprocessableEntity, ctx.FormValue("signature"), ctx.T("form.recipientinvalid"))
		}

		if msg.HTML != "" {
			images, err := mail.InlineImages(msg.HTML, msg.MessageID, imageSource(ctx, &uploads))
			if err != nil {
				return err
			}
			msg.Inline = images
		}

		// A signature change keeps the same uploads and message as a refused send.
		if _, ok := formParams["signature_apply"]; ok {
			chosen := ctx.FormValue("signature")
			choices, err := composeSignatures(ctx, settings)
			if err != nil {
				return err
			}
			sig, ok := chosenSignature(choices, chosen)
			if !ok {
				return render(http.StatusUnprocessableEntity, "", ctx.T("mail.signatureunavailable"))
			}
			if !switchSignOff(ctx, msg, choices, sig.Text, options.Forward != nil || options.InReplyTo != nil && !ctx.Profile().Writing.ReplyBelowQuote) {
				return render(http.StatusUnprocessableEntity, chosen, ctx.T("compose.signaturekept"))
			}
			return render(http.StatusOK, chosen, "")
		}

		// A draft may be addressed later; a message with nowhere to go is not sent.
		if !saveAsDraft && !discard && len(msg.To) == 0 && len(msg.Cc) == 0 && len(msg.Bcc) == 0 {
			return render(http.StatusUnprocessableEntity, ctx.FormValue("signature"), ctx.T("form.recipientneeded"))
		}

		return submit(func() error {
			if discard {
				back := ctx.NextOr(ctx.URL("mail.mailbox", "INBOX"))
				// Leaving is the act, and the draft is part of it: the reader is not told twice.
				ctx.Quiet()
				if err := p.DiscardDraft(ctx.Request().Context(), ctx.Login, msg, options.Draft); err != nil {
					return err
				}
				return ctx.FoundRedirect(back)
			}
			if saveAsDraft {
				drafts, uid, err := p.SaveDraft(ctx.Request().Context(), ctx.Login, msg, options.Draft)
				if err != nil {
					return err
				}
				// The saved draft's form cancels to where this one would have.
				again := url.Values{"part": {"1"}}
				if next := ctx.NextOr(""); next != "" {
					again.Set("next", next)
				}
				if autosave {
					return ctx.FoundRedirect(web.QueryPath(ctx.URL("mail.message.edit", drafts.Mailbox, uid), again))
				}
				return ctx.NoticeRedirect(ctx.T("notice.draftsaved"), web.QueryPath(ctx.URL("mail.message.edit", drafts.Mailbox, uid), again))
			}
			return p.submitCompose(ctx, sender, msg, options)
		})
	}

	return p.renderCompose(ctx, http.StatusOK, ibase, msg, settings, options.Signature, "")
}

// suggestions are what the features offer, each entry once, sorted.
func suggestions(ctx *web.Context) []string {
	var all []string
	for _, suggest := range ctx.Server.Suggest {
		all = append(all, suggest(ctx)...)
	}
	var out []string
	seen := make(map[string]bool)
	for _, entry := range all {
		if key := strings.ToLower(entry); !seen[key] {
			seen[key] = true
			out = append(out, entry)
		}
	}
	slices.Sort(out)
	return out
}

func (p *plugin) handleComposeNew(ctx *web.Context) error {
	// A new message opened under no account is the default account's, which the URL then names (ADR 1).
	if login := ctx.LoginFor(ctx.Profile().Writing.DefaultAccount); login != nil && ctx.Unified && ctx.Request().Method == http.MethodGet {
		q := ctx.Request().URL.Query()
		q.Set("account", login.Username())
		return ctx.FoundRedirect(web.QueryPath(ctx.Path("mail.compose"), q))
	}
	// Only a mailto URI is followed; redirecting to anything else would be an open redirect.
	if uri := ctx.QueryParam("mailto"); uri != "" {
		q := mail.Mailto(uri)
		if q == nil {
			return web.NewError(http.StatusBadRequest, ctx.T("compose.notmailto"))
		}
		if ctx.URLAccount() != "" {
			q.Set("account", ctx.URLAccount())
		}
		return ctx.FoundRedirect(web.QueryPath(ctx.Path("mail.compose"), q))
	}

	text := ctx.QueryParam("body")
	settings, err := mail.LoadSettings(ctx.Request().Context(), ctx.Login.Store())
	if err != nil {
		return err
	}
	chosen := settings.DefaultSignature
	sig, ok := settings.SignatureNamed(chosen)
	if !ok {
		chosen = ""
	}
	if text == "" {
		text = mail.WithSignature(text, signOff(ctx, sig.Text))
	}

	// An absent query parameter splits to [""], which is no recipient at all.
	splitRecipients := func(name string) []string {
		if q := ctx.QueryParam(name); q != "" {
			return strings.Split(q, ",")
		}
		return nil
	}

	return p.handleCompose(ctx, &mail.OutgoingMessage{
		From:        p.OwnIdentity(ctx.Login, settings, ctx.QueryParam("from")),
		To:          splitRecipients("to"),
		Cc:          splitRecipients("cc"),
		Bcc:         splitRecipients("bcc"),
		Subject:     ctx.QueryParam("subject"),
		MessageID:   mail.NewMessageID(),
		InReplyTo:   ctx.QueryParam("in-reply-to"),
		Text:        text,
		Attachments: uploaded(ctx),
	}, &mail.ComposeOptions{Signature: chosen})
}

// composeTooLarge answers a message form past its limit; what was typed did not arrive.
func composeTooLarge(ctx *web.Context) error {
	return web.NewError(http.StatusRequestEntityTooLarge, ctx.T("attach.toolarge"))
}

func handleComposeAttachment(ctx *web.Context) error {
	reader, err := ctx.Request().MultipartReader()
	if err != nil {
		return ctx.JSONError(http.StatusBadRequest, ctx.T("attach.invalid"))
	}
	form, err := web.ReadForm(reader)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return ctx.JSONError(http.StatusRequestEntityTooLarge, ctx.T("attach.toolarge"))
	} else if err != nil {
		return ctx.JSONError(http.StatusBadRequest, ctx.T("attach.invalid"))
	}
	// The session holds the uploads it takes; the rest go with the request.
	files := form.File["attachments"]
	delete(form.File, "attachments")
	defer form.Close()

	// Each upload's addresses go with it, so the page names no path of its own.
	type upload struct {
		ID     string `json:"id"`
		Src    string `json:"src"`
		Remove string `json:"remove"`
	}
	var uploads []upload
	err = putAttachments(ctx, files, func(uuid string) {
		uploads = append(uploads, upload{ID: uuid, Src: ctx.Path("mail.attachment", uuid), Remove: ctx.Path("mail.attachment.remove", uuid)})
	})
	if err == web.ErrAttachmentCacheSize {
		return ctx.JSONError(http.StatusBadRequest, ctx.T("attach.toolarge"))
	} else if err != nil {
		ctx.Logger().Printf("PutAttachment: %v\n", err)
		return ctx.JSONError(http.StatusBadRequest, ctx.T("attach.failed"))
	}
	return ctx.JSON(http.StatusOK, &uploads)
}

func formAttachment(f *web.File, id string) *mail.FormAttachment {
	return &mail.FormAttachment{Name: f.Filename, ContentType: f.Header.Get("Content-Type"), Body: f.Spool, ID: id}
}

func handleCancelAttachment(ctx *web.Context) error {
	uuid := ctx.Param("uuid")
	a := ctx.PopAttachment(uuid)
	if a != nil {
		a.Close()
	}
	return ctx.JSON(http.StatusOK, nil)
}

func (p *plugin) handleReply(ctx *web.Context) error {
	inReplyToPath, err := composeMessagePath(ctx)
	if err != nil {
		return err
	}

	var msg mail.OutgoingMessage
	if ctx.Request().Method == http.MethodGet {
		msg, err = p.populateMessageFromOriginalMessage(ctx, inReplyToPath)
		if err != nil {
			return err
		}
	}

	return p.handleCompose(ctx, &msg, &mail.ComposeOptions{InReplyTo: &inReplyToPath})
}

// composeMessagePath is the message path shared by the reply, forward, and
// draft edit workflows. The route still owns parsing and validating the path.
func composeMessagePath(ctx *web.Context) (mail.MessagePath, error) {
	mailbox, uid, err := MessageRef(ctx)
	return mail.MessagePath{Mailbox: mailbox, UID: uid}, err
}

// composeSourcePart loads the part named by a compose route. A blank part is
// resolved by mail.Quotable to the message's readable text part.
func composeSourcePart(ctx *web.Context, path mail.MessagePath) (*mail.IMAPMessage, *message.Entity, string, error) {
	partPath, err := mail.ParsePartPath(ctx.QueryParam("part"))
	if err != nil {
		return nil, nil, "", web.NewError(http.StatusBadRequest, err)
	}
	return quotablePart(ctx, path, partPath)
}

// readComposePart turns a source MIME part into the text used by reply or
// forward. Reply quotes the text; forward preserves it as the body.
func readComposePart(part *message.Entity, mimeType string, quote bool) (string, error) {
	var body string
	var err error
	switch mimeType {
	case "text/plain":
		body, err = mail.ReadText(part)
	case "text/html":
		body, err = mail.HTMLText(part.Body)
	default:
		return "", web.NewError(http.StatusBadRequest, fmt.Errorf("cannot forward %q part", mimeType))
	}
	if err != nil {
		return "", err
	}
	if quote {
		body, err = mail.Quote(strings.NewReader(body))
	}
	return body, err
}

func composeSourceAttachments(path mail.MessagePath, source *mail.IMAPMessage) []mail.Attachment {
	attachments := source.Attachments()
	out := make([]mail.Attachment, 0, len(attachments))
	for i := range attachments {
		out = append(out, &mail.IMAPAttachment{
			Mailbox: path.Mailbox,
			UID:     path.UID,
			Node:    &attachments[i],
		})
	}
	return out
}

// A bare link names no part, so the text part shown is fetched instead.
func quotablePart(ctx *web.Context, path mail.MessagePath, partPath []int) (*mail.IMAPMessage, *message.Entity, string, error) {
	msg, part, mimeType, err := mail.Quotable(ctx.Request().Context(), ctx.Login, path, partPath)
	if errors.Is(err, mail.ErrNoText) {
		return nil, nil, "", web.NewError(http.StatusBadRequest, err)
	}
	return msg, part, mimeType, err
}

func (p *plugin) populateMessageFromOriginalMessage(ctx *web.Context, inReplyToPath mail.MessagePath) (mail.OutgoingMessage, error) {
	var ret mail.OutgoingMessage

	inReplyTo, part, mimeType, err := composeSourcePart(ctx, inReplyToPath)
	if err != nil {
		return ret, err
	}

	quoted, err := readComposePart(part, mimeType, true)
	if err != nil {
		return ret, err
	}

	settings, err := mail.LoadSettings(ctx.Request().Context(), ctx.Login.Store())
	if err != nil {
		return ret, err
	}
	below := ctx.Profile().Writing.ReplyBelowQuote
	if inReplyTo.Envelope == nil {
		inReplyTo.Envelope = &imap.Envelope{}
	}
	ret.Text = replyBody(ctx, inReplyTo, quoted, below)
	ret.QuoteBelow = !below
	if quoted, err := p.quotedHTML(ctx, inReplyToPath, inReplyTo); err != nil {
		return ret, err
	} else if quoted != "" {
		ret.QuoteHTML = replyHTML(ctx, inReplyTo, quoted, below)
		ret.QuoteRich = true
	}

	ret.MessageID = mail.NewMessageID()
	if id := msgID(inReplyTo.Envelope.MessageID); id != "" {
		ret.InReplyTo = "<" + id + ">"
	}
	ret.References = inReplyTo.References
	if ret.References == "" && len(inReplyTo.Envelope.InReplyTo) == 1 {
		if id := msgID(inReplyTo.Envelope.InReplyTo[0]); id != "" {
			ret.References = "<" + id + ">"
		}
	}
	ret.References = strings.TrimSpace(ret.References + " " + ret.InReplyTo)
	// A mail to an identity is answered by that identity; Cc counts too.
	ret.From = p.ReplyIdentity(ctx.Login, settings, inReplyTo)
	replyTo := inReplyTo.Envelope.ReplyTo
	if len(replyTo) == 0 {
		replyTo = inReplyTo.Envelope.From
	}
	ret.To = mail.AddressStrings(replyTo)

	if ctx.QueryParam("list") != "" && inReplyTo.ListPost != "" {
		ret.To = []string{inReplyTo.ListPost}
	} else if ctx.QueryParam("all") != "" {
		filtered := mail.WithoutAccount(ctx.Login.Username(),
			inReplyTo.Envelope.To)
		ret.To = mail.AddressStrings(append(replyTo, filtered...))
		ret.Cc = mail.AddressStrings(inReplyTo.Envelope.Cc)
	}

	ret.Subject = inReplyTo.Envelope.Subject
	if !strings.HasPrefix(strings.ToLower(ret.Subject), "re:") {
		ret.Subject = "Re: " + ret.Subject
	}

	return ret, nil
}

// Not quoted: chevrons on every line are reply convention, not forward.
func forwardBody(ctx *web.Context, original *mail.IMAPMessage, body string) string {
	if original.Envelope == nil {
		original.Envelope = &imap.Envelope{}
	}
	var b strings.Builder
	b.WriteString("\n\n")
	b.WriteString(ctx.T("message.forwardedblock"))
	b.WriteString("\n")
	if from := original.Envelope.From; len(from) > 0 {
		fmt.Fprintf(&b, "From: %s\n", addressLine(from[0]))
	}
	fmt.Fprintf(&b, "Date: %s\n", ctx.Dates().Full(original.Date()))
	fmt.Fprintf(&b, "Subject: %s\n", original.Envelope.Subject)
	if to := original.Envelope.To; len(to) > 0 {
		fmt.Fprintf(&b, "To: %s\n", strings.Join(mail.AddressStrings(to), ", "))
	}
	b.WriteString("\n")
	b.WriteString(body)
	return b.String()
}

func forwardHTML(ctx *web.Context, original *mail.IMAPMessage, body string) template.HTML {
	head := strings.TrimSpace(forwardBody(ctx, original, ""))
	lines := strings.Split(html.EscapeString(head), "\n")
	return template.HTML(`<p dir="auto"><br></p>` + mail.WithSignatureHTML("", signOff(ctx, "")) + "\n" +
		`<p dir="` + lang.ParagraphDir(head) + `">` + strings.Join(lines, "<br>") + "</p>\n<div>" + body + "</div>\n")
}

func (p *plugin) quotedHTML(ctx *web.Context, path mail.MessagePath, msg *mail.IMAPMessage) (string, error) {
	raw := ctx.Path("mail.message.raw", msg.Mailbox, msg.UID)
	quoted, err := mail.QuotedHTML(ctx.Request().Context(), ctx.Login, path, msg, func(part *mail.IMAPPartNode) string {
		return raw + partQuery(*part, ctx.Login.Username())
	})
	if err != nil || quoted == "" {
		return "", err
	}
	return mail.ComposedHTML(p.composed, quoted), nil
}

func addressLine(a imap.Address) string {
	if a.Name != "" {
		return fmt.Sprintf("%s <%s>", a.Name, a.Addr())
	}
	return a.Addr()
}

func replyBody(ctx *web.Context, original *mail.IMAPMessage, quoted string, below bool) string {
	who := ""
	if from := original.Envelope.From; len(from) > 0 {
		who = from[0].Name
		if who == "" {
			who = from[0].Addr()
		}
	}
	when := ctx.Dates().Full(original.Date())
	attribution := ctx.Tf("message.wrote", when, who)
	sign := mail.WithSignature("", signOff(ctx, ""))
	if below {
		return attribution + "\n" + quoted + "\n" + sign
	}
	return sign + "\n\n" + attribution + "\n" + quoted
}

func replyHTML(ctx *web.Context, original *mail.IMAPMessage, quoted string, below bool) template.HTML {
	who := ""
	if from := original.Envelope.From; len(from) > 0 {
		who = from[0].Name
		if who == "" {
			who = from[0].Addr()
		}
	}
	when := ctx.Dates().Full(original.Date())
	attribution := ctx.Tf("message.wrote", when, who)
	head := `<p dir="` + lang.ParagraphDir(attribution) + `">` + html.EscapeString(attribution) + "</p>\n<blockquote>" + quoted + "</blockquote>\n"
	sign := mail.WithSignatureHTML("", signOff(ctx, ""))
	if below {
		return template.HTML(head + `<p dir="auto"><br></p>` + sign)
	}
	return template.HTML(`<p dir="auto"><br></p>` + sign + "\n" + head)
}

func handleForwardSelection(ctx *web.Context) error {
	mboxName := mailboxRef(ctx)
	params, err := formParams(ctx)
	if err != nil {
		return err
	}
	uids, err := mail.ParseUIDs(params["uids"])
	if err != nil {
		return web.NewError(http.StatusBadRequest, err)
	}
	back := ctx.NextOr(ctx.URL("mail.mailbox", mboxName))
	if len(uids) == 0 {
		return nothingSelected(ctx, back)
	}
	// One message is forwarded inline where it can be trimmed; several travel whole as attachments.
	if len(uids) == 1 {
		return ctx.FoundRedirect(ctx.URL("mail.message.forward", mboxName, uids[0]))
	}

	refs := make([]string, len(uids))
	for i, uid := range uids {
		refs[i] = fmt.Sprintf("%v", uid)
	}
	q := url.Values{"uids": {strings.Join(refs, ",")}}
	if a := ctx.URLAccount(); a != "" {
		q.Set("account", web.QueryValue(a))
	}
	return ctx.FoundRedirect(web.QueryPath(ctx.Path("mail.messages.forward", mboxName), q))
}

// A GET so the page can be reloaded; the selection arrives in the query.
func (p *plugin) handleForwardAttached(ctx *web.Context) error {
	mboxName := mailboxRef(ctx)
	uids, err := mail.ParseUIDs(strings.Split(ctx.QueryParam("uids"), ","))
	if err != nil || len(uids) == 0 {
		return web.NewError(http.StatusBadRequest, "no messages to forward")
	}
	paths := make([]mail.MessagePath, len(uids))
	for i, uid := range uids {
		paths[i] = mail.MessagePath{Mailbox: mboxName, UID: uid}
	}
	var msg mail.OutgoingMessage
	if ctx.Request().Method == http.MethodGet {
		if err := mail.AttachMessages(ctx.Request().Context(), ctx.Login, &msg, paths); err != nil {
			return err
		}
		msg.MessageID = mail.NewMessageID()
		msg.Subject = ctx.Tf("message.forwardcount", len(uids))
		msg.Text = mail.WithSignature("", signOff(ctx, ""))
		msg.QuoteBelow = true
	}
	return p.handleCompose(ctx, &msg, &mail.ComposeOptions{Attached: paths})
}

func (p *plugin) handleForward(ctx *web.Context) error {
	sourcePath, err := composeMessagePath(ctx)
	if err != nil {
		return err
	}

	var msg mail.OutgoingMessage
	if ctx.Request().Method == http.MethodGet {
		source, part, mimeType, err := composeSourcePart(ctx, sourcePath)
		if err != nil {
			return err
		}

		// Lossy HTML conversion; attaching the message instead keeps it whole.
		body, err := readComposePart(part, mimeType, false)
		if err != nil {
			return err
		}
		msg.Text = mail.WithSignature("", signOff(ctx, "")) + forwardBody(ctx, source, body)
		msg.QuoteBelow = true
		if quoted, err := p.quotedHTML(ctx, sourcePath, source); err != nil {
			return err
		} else if quoted != "" {
			msg.QuoteHTML = forwardHTML(ctx, source, quoted)
			msg.QuoteRich = true
		}

		if source.Envelope == nil {
			source.Envelope = &imap.Envelope{}
		}
		msg.MessageID = mail.NewMessageID()
		msg.Subject = source.Envelope.Subject
		if !strings.HasPrefix(strings.ToLower(msg.Subject), "fwd:") &&
			!strings.HasPrefix(strings.ToLower(msg.Subject), "fw:") {
			msg.Subject = "Fwd: " + msg.Subject
		}
		// A forward starts a thread of its own rather than joining the original's.
		if id := msgID(source.Envelope.MessageID); id != "" {
			msg.References = "<" + id + ">"
		}

		msg.Attachments = append(msg.Attachments, composeSourceAttachments(sourcePath, source)...)
		// The original travels whole as message/rfc822, as the major clients forward it, so the
		// recipient renders it verbatim rather than through our quoted copy.
		if err := mail.AttachMessages(ctx.Request().Context(), ctx.Login, &msg, []mail.MessagePath{sourcePath}); err != nil {
			return err
		}
	}

	return p.handleCompose(ctx, &msg, &mail.ComposeOptions{Forward: &sourcePath})
}

func (p *plugin) handleEdit(ctx *web.Context) error {
	sourcePath, err := composeMessagePath(ctx)
	if err != nil {
		return err
	}

	// TODO: somehow get the path to the In-Reply-To message (with a search?)

	var msg mail.OutgoingMessage
	if ctx.Request().Method == http.MethodGet {
		source, part, mimeType, err := composeSourcePart(ctx, sourcePath)
		if err != nil {
			return err
		}
		// A draft with an HTML twin names the alternative; the text inside is what is edited.
		if strings.HasPrefix(mimeType, "multipart/") && source.TextPart() != nil {
			source, part, mimeType, err = quotablePart(ctx, sourcePath, source.TextPart().Path)
			if err != nil {
				return err
			}
		}

		if !strings.EqualFold(mimeType, "text/plain") {
			err := fmt.Errorf("cannot edit %q part", mimeType)
			return web.NewError(http.StatusBadRequest, err)
		}

		if msg.Text, err = mail.ReadText(part); err != nil {
			return fmt.Errorf("failed to read part body: %v", err)
		}
		if msg.HTML, err = p.quotedHTML(ctx, sourcePath, source); err != nil {
			return fmt.Errorf("failed to read the draft's HTML: %v", err)
		}

		if source.Envelope == nil {
			source.Envelope = &imap.Envelope{}
		}
		if len(source.Envelope.From) > 0 {
			msg.From = source.Envelope.From[0].Addr()
		}
		msg.To = mail.AddressStrings(source.Envelope.To)
		msg.Subject = source.Envelope.Subject
		if ids := source.Envelope.InReplyTo; len(ids) > 0 {
			// Each id is cleaned and checked on its own; the joined header is several ids, not one.
			var clean []string
			for _, id := range ids {
				if c := msgID(id); c != "" {
					clean = append(clean, c)
				}
			}
			if len(clean) > 0 {
				msg.InReplyTo = "<" + strings.Join(clean, ">, <") + ">"
			}
		}
		if id := msgID(source.Envelope.MessageID); id != "" {
			msg.MessageID = "<" + id + ">"
		}

		msg.Attachments = append(msg.Attachments, composeSourceAttachments(sourcePath, source)...)
	}

	return p.handleCompose(ctx, &msg, &mail.ComposeOptions{Draft: &sourcePath})
}
