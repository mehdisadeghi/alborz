package web

import (
	"context"
	"errors"
	"net/url"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/pim/contacts"
	"git.mehdix.org/alborz/pim/dav"
	pimweb "git.mehdix.org/alborz/pim/web"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-webdav/carddav"
)

func registerRoutes(p *plugin, g *web.Group) {
	guard := func(h func(*web.Context) error) func(*web.Context) error {
		return pimweb.Guarded(contacts.ErrNoAddressBook, "contacts.books.create", h)
	}
	GET, POST, Page, download := pimweb.GuardedRoutes(g, guard)
	upload := pimweb.GuardedUpload(g, guard)
	POST("list", "/contacts", pimweb.HandleChoose(p.DAV, "contacts.list", "book", contacts.Choose))
	GET("list", "/contacts", p.contacts)
	POST("export", "/contacts/export", pimweb.HandleExport(p.Client, "contacts.list",
		func(ctx *web.Context) string { return ctx.T("nav.contacts") + ".vcf" }, contacts.Join))
	POST("refresh", "/contacts/refresh", pimweb.HandleRefresh(p.DAV, "contacts.list"))
	Page("copy", "/contacts/copy", p.copyContacts)
	GET("contact", "/contacts/{path}", p.contact)
	Page("contact.copy", "/contacts/{path}/copy", p.transferContact(false))
	Page("contact.move", "/contacts/{path}/move", p.transferContact(true))

	download("contact.raw", "/contacts/{path}/raw", func(ctx *web.Context) error { return pimweb.Raw(ctx, p.Client) })
	page := p.collectionPage()
	Page("books.create", "/address-books/create", page.HandleCreate(p.DAV, p.createForm))
	GET("exportall", "/contacts/export-all", page.HandleExportAll("contacts.list", "address-books.zip"))
	contactsImport, contactsOver := page.HandleImportPage(p.DAV, "contacts.list", "nav.contacts", "contacts.import", "contacts.importhint", "contact", false)
	GET("import", "/contacts/import", contactsImport)
	upload("import", "/contacts/import", pimweb.ImportBodySize, contactsImport, contactsOver)
	Page("book", "/address-books/{path}", page.Handle(p.DAV))
	Page("book.copy", "/address-books/{path}/copy", page.HandleCopy(p.DAV))
	POST("book.delete", "/address-books/{path}/delete", page.HandleDelete(p.DAV))
	upload("book.import", "/address-books/{path}/import", pimweb.ImportBodySize, page.HandleImport, page.HandleImportTooLarge)
	download("book.export", "/address-books/{path}/export", page.HandleExport)
	POST("book.share", "/address-books/{path}/share", page.HandleShare(p.DAV))
	POST("book.unshare", "/address-books/{path}/unshare", page.HandleUnshare(p.DAV))
	POST("book.access", "/address-books/{path}/access", page.HandleAccess(p.DAV))
	POST("book.accept", "/address-books/{path}/accept", page.HandleAnswer(p.DAV, true))
	POST("book.decline", "/address-books/{path}/decline", page.HandleAnswer(p.DAV, false))
	GET("contact.create", "/contacts/create", p.updateContact)
	upload("contact.create", "/contacts/create", photoBodySize, p.updateContact, photoTooLarge)
	GET("contact.edit", "/contacts/{path}/edit", p.updateContact)
	upload("contact.edit", "/contacts/{path}/edit", photoBodySize, p.updateContact, photoTooLarge)
	POST("color", "/contacts/color", p.color)
	POST("contact.group", "/contacts/{path}/group", p.groupContact)
	POST("contact.color", "/contacts/{path}/color", p.color)
	POST("contact.photo.delete", "/contacts/{path}/photo/delete", p.deletePhoto)
	remove := pimweb.NoticeHandler(p.Client, "contacts.list", "notice.contactsdeleted", pimweb.Delete[*carddav.Client])
	POST("contact.delete", "/contacts/{path}/delete", remove)
	POST("delete", "/contacts/delete", remove)
	POST("frommessage", "/contacts/from-message", p.importFromMessage)
	POST("add", "/contacts/add", p.addAddress)
}

func (p *plugin) warm(_ *web.Context, s *alborz.Login) {
	p.DAV.Warm(s, func(bg context.Context) error { return p.WarmAccount(bg, s) })
}

func (p *plugin) createForm(ctx *web.Context) (pimweb.CreateForm, error) {
	rail, err := p.bookRail(ctx)
	if err != nil && !errors.Is(err, contacts.ErrNoAddressBook) {
		return pimweb.CreateForm{}, err
	}
	return pimweb.CreateForm{Rail: rail, Title: ctx.T("contacts.newbook"), Section: ctx.T("nav.contacts"), List: ctx.Path("contacts.list"),
		Made: func(string) (string, string) { return ctx.T("notice.bookcreated"), ctx.Path("contacts.list") }}, nil
}

func (p *plugin) invitations(ctx *web.Context) (*pimweb.RailInvitations, error) {
	return pimweb.Invitations(ctx, p.DAV, p.collectionPage().Collection)
}

func (p *plugin) collectionPage() pimweb.Page {
	return pimweb.Page{
		Collection: "contacts.book",
		Sections:   []pimweb.Section{{List: "contacts.list", Label: "nav.contacts", Kind: "contacts", Holds: func([]string) bool { return true }}},
		Field:      "book",
		Ext:        ".vcf",
		Forget:     p.DAV.Forget,
		Show:       contacts.Show,
		Rail:       func(ctx *web.Context, _ string) (pimweb.Rail, error) { return p.bookRail(ctx) },
		Create: func(ctx *web.Context, _, name, place string) (string, error) {
			return p.DAV.Create(ctx.Request().Context(), ctx.Login, name, dav.DefaultColor, place, nil)
		},
		Import: func(ctx *web.Context, path string, raw []byte) (int, error) {
			c, _, err := p.Open(ctx.Request().Context(), ctx.Login)
			if err != nil {
				return 0, err
			}
			return contacts.Import(ctx.Request().Context(), c, path, raw)
		},
		Export: func(ctx *web.Context, path string, _, _ time.Time) ([]byte, error) {
			c, _, err := p.Open(ctx.Request().Context(), ctx.Login)
			if err != nil {
				return nil, err
			}
			return contacts.Export(ctx.Request().Context(), c, path)
		},
		Lookup: func(ctx *web.Context, path string) (dav.Collection, error) {
			return pimweb.LookupCollection(ctx, path, p.Open)
		},
		Count: func(ctx *web.Context, info dav.Collection, _ string) (int, error) {
			return p.DAV.CountObjects(ctx.Request().Context(), ctx.Login, info.Path)
		},
	}
}

func (p *plugin) bookRail(ctx *web.Context) (pimweb.Rail, error) {
	rail := pimweb.Rail{Path: ctx.Path("contacts.list"), Field: "book", ItemClass: "addressbook-item", Action: ctx.Path("contacts.list"), Edit: "contacts.book",
		NewHref: ctx.Path("contacts.books.create") + "?next=" + web.QueryValue(ctx.Request().URL.RequestURI()), NewLabel: ctx.T("contacts.newbook"),
		ImportHref: ctx.Path("contacts.import"), ImportLabel: ctx.T("contacts.import")}
	// The form opens on the account in view.
	if scope := ctx.URLAccount(); scope != "" {
		rail.NewHref += "&account=" + web.QueryValue(scope)
	}
	accounts, err := p.pooledBooks(ctx)
	if err != nil {
		return rail, err
	}
	if rail.Invitations, err = p.invitations(ctx); err != nil {
		return rail, err
	}
	infos, _, err := contacts.Visible(ctx.Request().Context(), accounts, ctx.URLAccount(), nil)
	rail.Items = infos
	// Starred stays beside the collections on every page of the section, forms included.
	rail.Views = map[string]any{"path": ctx.Path("contacts.list"), "view": ctx.QueryParam("view"), "account": ctx.URLAccount()}
	if err != nil {
		return rail, err
	}
	// Groups and categories narrow the list, so the rail carries them on every list page.
	list, err := p.contactList(ctx)
	if err != nil {
		return rail, err
	}
	rail.Groups = contactGroupRows(ctx, list.Groups, list.Group, ctx.URLAccount())
	rail.Categories = contactCategoryRows(ctx, list.Categories, list.Category, ctx.URLAccount())
	// The new-group action stays on the rail wherever it is drawn, as every action does.
	q := url.Values{"kind": {"group"}}
	if account := ctx.URLAccount(); account != "" {
		q.Set("account", account)
	}
	rail.GroupNew = map[string]any{"href": web.QueryPath(ctx.Path("contacts.contact.create"), q),
		"label": ctx.T("contacts.newgroup")}
	return rail, nil
}
