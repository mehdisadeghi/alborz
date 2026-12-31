package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	netmail "net/mail"
	"slices"
	"strings"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/mail"
	"git.mehdix.org/alborz/pim"
	"git.mehdix.org/alborz/pim/contacts"
	"git.mehdix.org/alborz/pim/dav"
	"git.mehdix.org/alborz/pim/store"
	pimweb "git.mehdix.org/alborz/pim/web"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-webdav/carddav"
)

func (p *plugin) pooledBooks(ctx *web.Context) ([]pim.Account[*carddav.Client], error) {
	return pimweb.Pooled(ctx, p.DAV, p.Open, contacts.ErrNoAddressBook)
}

type plugin struct{ *contacts.Books }

// Mount serves contacts and returns the address books it serves.
func Mount(g *web.Group, st *store.Store) (*contacts.Books, error) {
	srv := g.Server()
	b, err := contacts.New(srv.Server, st)
	if err != nil {
		return nil, err
	}
	p := &plugin{b}

	registerRoutes(p, g)
	pimweb.RegisterTrash(g, p.DAV.Store, pimweb.TrashSection{Name: "trash", Route: "contacts.trash", Path: "/contacts/trash",
		Section: "nav.contacts", Home: "contacts.list", Match: pimweb.TrashComponent(store.AddressBook, ""), Rail: p.bookRail})
	srv.Searchers = append(srv.Searchers, web.Searcher{Kind: "contacts", Answers: []string{web.StarKey}, Rows: "contacts-found", Search: p.found})
	web.Extend(srv, p.collectionPage().ShowOffer(p.DAV))
	// Calendar registers first, so the collections on alborz come last.
	srv.OnServers = append(srv.OnServers, pimweb.Cards(p.DAV, "settings.davcontacts", bookAbilities), pimweb.HereCard)
	srv.OnAccountReady = append(srv.OnAccountReady, p.warm, p.seed)

	// A card attached to a mail is filed from its own row.
	web.Extend(srv, func(ctx *web.Context, data *mail.Shown) error {
		if !data.Message.HasAttachment("text/vcard", "text/x-vcard", "text/directory") {
			return nil
		}
		groups, err := p.writableBookGroups(ctx)
		if err != nil || len(groups) == 0 {
			return nil
		}
		data.ImportBooks = groups
		return nil
	})

	// A list links a known person's wire name to their card; the card's name only shows when the
	// wire carried none.
	web.Extend(srv, func(ctx *web.Context, data *mail.ListShown) error {
		seen := map[string]bool{}
		found := map[string]mail.ContactCard{}
		for i := range data.Messages {
			row := &data.Messages[i]
			if row.Envelope == nil {
				continue
			}
			acct := row.Account
			if acct == "" {
				acct = ctx.Login.Username()
			}
			if seen[acct] {
				continue
			}
			seen[acct] = true
			login := ctx.LoginFor(acct)
			if login == nil {
				continue
			}
			cards, err := p.Named(ctx.Request().Context(), login)
			if err != nil {
				continue // Fail closed: a book that does not answer leaves the rows as written.
			}
			for _, c := range cards {
				ref := mail.ContactCard{
					Name: c.Name,
					URL:  pimweb.ObjectURL(ctx, "contacts.contact", c.Path, cmp.Or(c.Account, login.Username()), nil),
				}
				found[c.Email] = ref
				found[strings.ToLower(c.Email)] = ref
			}
		}
		if len(found) == 0 {
			return nil
		}
		data.ContactOf = found
		return nil
	})

	// A header names a contact whose card holds the address, and offers to file addresses that
	// are not there yet. One round trip to the books answers both.
	web.Extend(srv, func(ctx *web.Context, data *mail.Shown) error {
		env := data.Message.Envelope
		if env == nil {
			return nil
		}
		acct := data.Message.Account
		if acct == "" {
			acct = ctx.Login.Username()
		}
		login := ctx.LoginFor(acct)
		if login == nil {
			return nil
		}
		cards, err := p.Named(ctx.Request().Context(), login)
		if err != nil {
			return nil // Fail closed: an unreadable book offers no name and no quick add.
		}
		if len(cards) > 0 {
			data.ContactOf = map[string]mail.ContactCard{}
			for _, a := range slices.Concat(env.From, env.To, env.Cc) {
				if c, ok := contacts.MatchCard(cards, a.Addr()); ok {
					// A book the login itself owns names no account, and a pooled reader still
					// needs to be told which login to open it with.
					ref := mail.ContactCard{
						Name: c.Name,
						URL:  pimweb.ObjectURL(ctx, "contacts.contact", c.Path, cmp.Or(c.Account, login.Username()), nil),
					}
					data.ContactOf[a.Addr()] = ref
					data.ContactOf[strings.ToLower(a.Addr())] = ref
				}
			}
		}
		groups, err := p.writableBookGroups(ctx)
		if err != nil || len(groups) == 0 {
			return nil
		}
		var addrs []*netmail.Address
		mine := map[string]bool{}
		for _, l := range ctx.Logins() {
			mine[strings.ToLower(l.Username())] = true
		}
		for _, a := range slices.Concat(env.From, env.To, env.Cc) {
			// A card already holds the address, and the reader's own is never worth filing.
			if _, known := contacts.MatchCard(cards, a.Addr()); known || mine[strings.ToLower(a.Addr())] {
				continue
			}
			addrs = append(addrs, &netmail.Address{Name: a.Name, Address: a.Addr()})
		}
		if len(addrs) == 0 {
			return nil
		}
		data.Contact = &mail.ContactOffer{Addresses: contacts.Distinct(addrs), Books: groups}

		// 1-click add to contacts: a normal address book makes the sender trusted (ADR 106);
		// previous recipients is not trust.
		if len(env.From) == 0 {
			return nil
		}
		sender := env.From[0].Addr()
		if sender == "" {
			return nil
		}
		if _, known := contacts.MatchCard(cards, sender); known {
			return nil
		}
		for _, g := range groups {
			if g.Account != login.Username() {
				continue
			}
			for _, c := range g.Collections {
				prev, err := p.IsPrevious(ctx.Request().Context(), login, c)
				if err != nil || prev || !c.Writable {
					continue
				}
				if from := env.From[0]; from.Name != "" {
					data.Contact.QuickAddress = from.Name + " <" + sender + ">"
				} else {
					data.Contact.QuickAddress = sender
				}
				data.Contact.QuickBook = g.Account + "|" + c.Path
				return nil
			}
		}
		return nil
	})

	srv.OnSent = append(srv.OnSent, func(ctx *web.Context, sender *alborz.Login, to []*netmail.Address) error {
		return p.Remember(ctx.Request().Context(), sender, ctx.T("contacts.previous"), to, false)
	})

	// Every signed-in account's books, since the From field can name any of them.
	srv.Suggest = append(srv.Suggest, func(ctx *web.Context) []string {
		results := dav.Across(ctx.Request().Context(), ctx.Logins(), (*alborz.Login).Username, func(reqCtx context.Context, s *alborz.Login) ([]*netmail.Address, error) {
			c, books, err := p.Open(reqCtx, s)
			if err != nil {
				return nil, err
			}
			return contacts.Emails(reqCtx, c, books)
		})
		var entries []string
		for _, result := range results {
			// Suggestions are a convenience: a missing or silent address book must not block compose.
			if result.Err != nil && !errors.Is(result.Err, contacts.ErrNoAddressBook) {
				ctx.Logger().Printf("carddav: suggestions from %s: %v", result.Site.Username(), result.Err)
			}
			// Written as a recipient is, name before address, since it is inserted verbatim.
			for _, a := range result.Value {
				entry := a.Address
				if a.Name != "" {
					entry = a.String()
				}
				entries = append(entries, entry)
			}
		}
		return entries
	})

	return b, nil
}

func (p *plugin) writableBookGroups(ctx *web.Context) ([]dav.Group, error) {
	accounts, err := p.pooledBooks(ctx)
	if err != nil {
		return nil, err
	}
	collections, _, err := contacts.Visible(ctx.Request().Context(), accounts, "", nil)
	if err != nil {
		return nil, err
	}
	return pimweb.VisibleDestinations(collections), nil
}

func bookAbilities(found dav.Advertised) []web.Ability {
	return []web.Ability{
		{Label: "settings.davability3", Hint: "settings.davability3hint", Have: found.Has("3")},
		{Label: "settings.davabilityacl", Hint: "settings.davabilityaclhint", Have: found.Has("access-control")},
		{Label: "settings.davabilitycards", Hint: "settings.davabilitycardshint", Have: found.Has("addressbook")},
		{Label: "settings.davabilitymkcol", Hint: "settings.davabilitymkcolhint", Have: found.Has("extended-mkcol")},
	}
}

func (p *plugin) importFromMessage(ctx *web.Context) error {
	acct, bookPath, ok := strings.Cut(ctx.FormValue("addressbook"), "|")
	login := ctx.LoginFor(acct)
	if !ok || login == nil {
		return web.NewError(http.StatusBadRequest, "no address book to file it in")
	}
	c, books, err := p.Open(ctx.Request().Context(), login)
	if err != nil {
		return err
	}
	if book := dav.At(books, bookPath); book == nil || !book.Writable {
		return web.NewError(http.StatusBadRequest, "no address book to file it in")
	}
	to := ctx.Path("contacts.list")
	if acct != ctx.Login.Username() {
		to = web.AccountURL(to, acct)
	}
	return pimweb.ImportMessagePart(ctx, "import.vcf", ctx.NextOr(to), func(raw []byte) (int, error) {
		return contacts.Import(ctx.Request().Context(), c, bookPath, raw)
	})
}

// addAddress adds one of a message's addresses to the address book chosen.
func (p *plugin) addAddress(ctx *web.Context) error {
	addr, err := netmail.ParseAddress(ctx.FormValue("address"))
	if err != nil {
		return web.NewError(http.StatusBadRequest, err)
	}
	to, err := pimweb.Destination(ctx, ctx.FormValue("addressbook"), p.Open, func(book dav.Collection) bool { return book.Writable })
	if errors.Is(err, pim.ErrNoDestination) {
		return web.NewError(http.StatusBadRequest, "no address book to add it to")
	} else if err != nil {
		return err
	}
	books, err := p.DAV.Collections(ctx.Request().Context(), ctx.LoginFor(to.Account))
	if err != nil {
		return err
	}
	book := dav.At(books, to.Path)
	back := ctx.NextOr(ctx.URL("contacts.list"))
	held, err := contacts.Emails(ctx.Request().Context(), to.Client, []dav.Collection{*book})
	if err != nil {
		return err
	}
	if slices.ContainsFunc(held, func(a *netmail.Address) bool { return strings.EqualFold(a.Address, addr.Address) }) {
		sentence := ctx.T("notice.contactknown")
		ctx.Notify(web.Notice{Kind: web.NoticeDone,
			Text:   fmt.Sprintf(sentence, addr.Address, book.Name),
			Markup: template.HTML(fmt.Sprintf(sentence, web.NoticeName(addr.Address), web.NoticeName(book.Name)))})
		return ctx.FoundRedirect(back)
	}
	ao, err := contacts.AddCard(ctx.Request().Context(), to.Client, to.Path, addr)
	if err != nil {
		return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeFailed, Text: fmt.Sprintf(ctx.T("form.saverefused"), err)}, back)
	}
	named := contacts.AddressObject{AddressObject: ao}
	sentence := ctx.T("notice.contactcreated")
	href := web.AccountURL(ctx.Path("contacts.contact", named.Path), to.Account)
	ctx.Notify(web.Notice{Kind: web.NoticeDone,
		Text:   fmt.Sprintf(sentence, named.DisplayName()),
		Markup: template.HTML(fmt.Sprintf(sentence, web.NoticeLink(named.DisplayName(), href)))})
	return ctx.FoundRedirect(back)
}

// seed fills Previous recipients from Sent, once per account.
func (p *plugin) seed(ctx *web.Context, s *alborz.Login) {
	name, log := ctx.T("contacts.previous"), ctx.Logger()
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), dav.WarmBudget)
		defer cancel()
		if err := p.Seed(bg, s, name); err != nil {
			log.Printf("carddav: previous recipients of %s: %v", s.Username(), err)
		}
	}()
}
