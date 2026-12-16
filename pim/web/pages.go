package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/pim"
	"git.mehdix.org/alborz/pim/calendar"
	"git.mehdix.org/alborz/pim/dav"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
)

// CollectionRenderData renders collection.html, a calendar's, task list's or address book's own page.
type CollectionRenderData struct {
	web.PageData[Rail]
	Name  string
	Color string
	// Shown is the name and colour the form was drawn from, which a save compares the form against.
	Shown   string
	Path    string
	Account string
	// Holds states what the page's section lists of the collection, empty when the server would not say;
	// Also states each kind it holds besides, and Empty that it holds nothing.
	Holds string
	Also  []string
	Empty bool
	// Collection is the route of the page, whose actions are its routes beneath; Query is what the page's
	// address hands each of them: its account, its section and the page it was opened from.
	Collection string
	Query      template.URL
	// For names the section the page is in, as the links to it do.
	For       string
	ListHref  string
	BackLabel string
	// Ext is the export and import file type; OffersRange says the export takes a date range.
	Ext         string
	OffersRange bool
	// Feed is the address a subscribed calendar is filled from.
	Feed string
	// SharedBy owns a collection this account was invited to; Sharing is the owner's view, nil elsewhere.
	SharedBy string
	Writable bool
	Sharing  *Sharing
	// Offer is this account's share as invitee: the whole page while unanswered, a line once accepted.
	Offer *Offer
	// Place is the source the collection is kept on (ADR 28), Host the server's name; empty when unknown.
	Place, Host string
}

// NewCollectionRenderData renders create-collection.html; only a calendar offers Holds.
type NewCollectionRenderData struct {
	web.PageData[Rail]
	Accounts    []web.Account
	Name        string
	Account     string
	Color       string
	Title       string
	ListHref    string
	BackLabel   string
	OffersHolds bool
	Holds       string
	// Places are where the collection can go, and Place the chosen one (ADR 28).
	Places []dav.Group
	Place  string
	// Picked says the form came back with a place chosen.
	Picked bool
	// Scope is the account the page was in, empty on a merged page.
	Scope string
	Next  string
}

// DestinationRenderData renders the shared calendar/destination form.
type DestinationRenderData struct {
	web.PageData[Rail]
	Section, Home string
	Title, Lead   string
	Label, Save   string
	// Action is where the form posts; empty posts to the page's own address.
	Action string
	// Key is the picker's remembered choice, one per action and kind of object.
	Key    string
	Groups []dav.Group
	Paths  []string
	Next   string
	// Account and Path are the collection the picker opens on; From is the one
	// every object sits in, which a remembered choice never reopens on.
	Account, Path, From string
}

// Preselect opens the picker for the objects at refs ("account|path") on the
// first collection of the first one's account that holds none of them, else on
// the first such collection of another account (ADR 88).
func (d *DestinationRenderData) Preselect(refs ...string) {
	held := map[string]bool{}
	account := ""
	for _, ref := range refs {
		acct, object, _ := strings.Cut(ref, "|")
		if account == "" {
			account = acct
		}
		for _, g := range d.Groups {
			if c := dav.Holding(g.Collections, acct, object); c != nil {
				held[acct+"|"+c.Path] = true
			}
		}
	}
	if len(held) == 1 {
		for from := range held {
			d.From = from
		}
	}
	for _, own := range []bool{true, false} {
		for _, g := range d.Groups {
			for _, c := range g.Collections {
				if (g.Account == account) == own && !held[g.Account+"|"+c.Path] {
					d.Account, d.Path = g.Account, c.Path
					return
				}
			}
		}
	}
}

// DestinationRefusal maps the shared missing-DAV-destination condition to the
// common form refusal while leaving all other errors unchanged.
func DestinationRefusal(ctx *web.Context, err error, refuse func(string) error) (bool, error) {
	if errors.Is(err, pim.ErrNoDestination) {
		return true, refuse(ctx.T("form.destinationneeded"))
	}
	return false, err
}

// Asks says the reader must name the place: with several accounts and none named, a preselection would choose for them.
func (d *NewCollectionRenderData) Asks() bool {
	return d.Chooses() && d.Scope == ""
}

// Chooses says whether there is more than one place to pick from.
func (d *NewCollectionRenderData) Chooses() bool {
	n := 0
	for _, g := range d.Places {
		n += len(g.Collections)
	}
	return n > 1
}

// CreateForm is what a kind says about its form for a new collection.
type CreateForm struct {
	Rail           Rail
	Title, Section string
	List           string
	// Holds is "events", "tasks", "journal" or "both" as the form opens, empty for an address book.
	Holds       string
	OffersHolds bool
	// Made is the sentence and list for the collection made, by what it holds.
	Made func(holds string) (sentence, list string)
}

var held = map[string][]string{"events": {"VEVENT"}, "tasks": {"VTODO"}, "journal": {"VJOURNAL"}, "both": {"VEVENT", "VTODO"}}

// HandleCreate adds a collection to the chosen account and place, asking for the component set up front.
func (pg Page) HandleCreate(p *dav.Provider, form func(*web.Context) (CreateForm, error)) func(*web.Context) error {
	return func(ctx *web.Context) error {
		f, err := form(ctx)
		if err != nil {
			return err
		}
		data := &NewCollectionRenderData{
			PageData:    *web.NewPageData(ctx, f.Title, f.Rail),
			Accounts:    ctx.Accounts(),
			Account:     ctx.Login.Username(),
			Scope:       ctx.URLAccount(),
			Color:       dav.DefaultColor,
			Title:       f.Title,
			ListHref:    f.List,
			BackLabel:   f.Section,
			OffersHolds: f.OffersHolds,
			Holds:       f.Holds,
			Places:      Places(ctx, p),
			Next:        ctx.NextOr(""),
		}
		data.Account, data.Place = ReadPlace(ctx, p, data.Account)
		if ctx.Request().Method != http.MethodPost {
			return ctx.Render(http.StatusOK, "pim/collection-create", data)
		}

		data.Name = strings.TrimSpace(ctx.FormValue("name"))
		data.Color = ctx.FormValue("color")
		// A place the form had to ask for, or one that is no account's, is not chosen for the reader.
		posted := ctx.FormValue("place")
		data.Picked = posted == data.Account+"|"+data.Place
		if posted == "" && data.Asks() || posted != "" && !data.Picked {
			return web.RenderRefused(ctx, "pim/collection-create", data, ctx.T("form.destinationneeded"))
		}
		// A form that offers no choice cannot be posted one.
		if h := ctx.FormValue("holds"); f.OffersHolds && held[h] != nil {
			data.Holds = h
		}
		if data.Name == "" {
			return web.RenderRefused(ctx, "pim/collection-create", data, ctx.T("form.nameneeded"))
		}
		if data.Place == dav.SourceHere && !dav.ValidLocalCollectionName(data.Name) {
			return web.RenderRefused(ctx, "pim/collection-create", data, ctx.T("form.localcollectionname"))
		}
		login := ctx.LoginFor(data.Account)
		if login == nil {
			return web.NewError(http.StatusBadRequest, "not signed in to that account")
		}
		sentence, list := f.Made(data.Holds)
		path, err := p.Create(ctx.Request().Context(), login, data.Name, data.Color, data.Place, held[data.Holds])
		if err != nil {
			message := Refusal(ctx, err)
			if errors.Is(err, dav.ErrNameTaken) {
				message = ctx.Tf("form.nametaken", data.Name)
			} else if errors.Is(err, dav.ErrPlaceDown) {
				message = placeDown(ctx, err)
			}
			return web.RenderRefused(ctx, "pim/collection-create", data, message)
		}
		if err := pg.Show(ctx.Request().Context(), login, path); err != nil {
			return ctx.NotifyRedirect(Refused(ctx, err), ctx.AccountPath(list))
		}
		// A 2xx is not taken as proof; listing again shows what the reader will see, and where.
		infos, err := p.Collections(ctx.Request().Context(), login)
		info := dav.At(infos, path)
		if err != nil || info == nil {
			return web.RenderRefused(ctx, "pim/collection-create", data, ctx.Tf("form.collectionnotlisted", data.Name))
		}
		object := ctx.Path(pg.Collection, path)
		// The new collection's own section, narrowed to it, so the rail marks what was made.
		shown := pg.narrowed(ctx.Path(pg.section(ctx, info.Components).List), data.Account, path)
		return Landed(ctx, sentence, data.Name, object, shown, data.Account)
	}
}

// CopyRenderData renders collection-copy.html: where a copy of a collection goes, and what it is called.
type CopyRenderData struct {
	web.PageData[Rail]
	Title, BackLabel, ListHref, Hint string
	// Destinations are the form's choices, grouped by account; each collection's Path is the form value.
	Destinations []dav.Group
	// To is the choice the form opens on; Name and Colour the new collection is made with.
	To, Name, Color string
	Next            string
}

// HandleCopy copies the collection to a destination the form names: an existing collection of
// the kinds it holds, or a new one, named and coloured by the form, on any place an account has.
// The source stays as it was; the notice after a whole copy offers its page, where deleting it stays
// the reader's own step.
func (pg Page) HandleCopy(p *dav.Provider) func(*web.Context) error {
	return func(ctx *web.Context) error {
		collPath := pg.collectionPath(ctx)
		info, err := pg.Lookup(ctx, collPath)
		if err != nil {
			return err
		}
		source := ctx.Login
		back := pg.pageOf(ctx, collPath)
		rail, err := pg.Rail(ctx, ctx.Path(pg.section(ctx, info.Components).List))
		if err != nil {
			return err
		}
		// A destination takes every kind the source holds, or the copy's objects find no home there.
		holds := func(c dav.Collection) bool {
			for _, comp := range info.Components {
				if !slices.Contains(c.Components, comp) {
					return false
				}
			}
			return true
		}
		data := &CopyRenderData{
			PageData:  *web.NewPageData(ctx, ctx.T("collection.copytitle"), rail),
			Title:     ctx.T("collection.copytitle"),
			BackLabel: ctx.T(pg.section(ctx, info.Components).Label),
			ListHref:  ctx.Path(pg.section(ctx, info.Components).List),
			Hint:      ctx.T("collection.copyhint"),
			Name:      info.Name,
			Color:     info.Color,
			Next:      ctx.NextOr(""),
		}
		if data.Color == "" {
			data.Color = dav.DefaultColor
		}
		// The choices: every writable collection of the kinds, then a new one on each place.
		places := Places(ctx, p)
		for _, login := range ctx.Logins() {
			group := dav.Group{Account: login.Username()}
			for _, item := range rail.Items {
				acct := item.Account
				if acct == "" {
					// The rail names the reader's own account by none.
					acct = source.Username()
				}
				if acct != login.Username() {
					continue
				}
				if !item.Writable || !holds(item) || item.Path == info.Path {
					continue
				}
				group.Collections = append(group.Collections, dav.Collection{Path: login.Username() + "|" + item.Path, Name: item.Name})
			}
			for _, place := range places {
				if place.Account != login.Username() {
					continue
				}
				for _, at := range place.Collections {
					group.Collections = append(group.Collections, dav.Collection{Path: newPrefix + login.Username() + "|" + at.Path, Name: fmt.Sprintf(ctx.T("import.newon"), at.Name)})
				}
			}
			if len(group.Collections) > 0 {
				data.Destinations = append(data.Destinations, group)
			}
		}
		// The form opens on the reader's own account, on its first choice.
		for _, group := range data.Destinations {
			if group.Account == source.Username() && len(group.Collections) > 0 {
				data.To = group.Collections[0].Path
				break
			}
		}
		if data.To == "" && len(data.Destinations) > 0 {
			data.To = data.Destinations[0].Collections[0].Path
		}
		page := func(status int, refusal string) error {
			data.Refused(refusal)
			return ctx.Render(status, "pim/collection-copy", data)
		}
		if ctx.Request().Method != http.MethodPost {
			return page(http.StatusOK, "")
		}
		data.To = ctx.FormValue("to")
		data.Name = strings.TrimSpace(ctx.FormValue("name"))
		data.Color = ctx.FormValue("color")
		// The form's answer is read before the source is buffered, so a bad form costs no export.
		place, isNew := strings.CutPrefix(data.To, newPrefix)
		acct, at, ok := strings.Cut(place, "|")
		dest := ctx.LoginFor(acct)
		if data.To == "" || !ok || dest == nil {
			return page(http.StatusUnprocessableEntity, ctx.T("form.destinationneeded"))
		}
		if isNew {
			if data.Name == "" {
				return page(http.StatusUnprocessableEntity, ctx.T("form.nameneeded"))
			}
			if at == dav.SourceHere && !dav.ValidLocalCollectionName(data.Name) {
				return page(http.StatusUnprocessableEntity, ctx.T("form.localcollectionname"))
			}
			if data.Color == "" {
				data.Color = dav.DefaultColor
			}
		}
		// The copy is read as the source's reader and written as the destination's, as an import is.
		raw, exportErr := pg.Export(ctx, collPath, time.Time{}, time.Time{})
		var left *pim.LeftOutError
		if errors.As(exportErr, &left) {
			// What was left out is told with the copy's own notice, not replaced by it.
			ctx.Logger().Printf("export: %v", left)
		} else if exportErr != nil && !errors.Is(exportErr, pim.ErrNothingToExport) {
			return ctx.NotifyRedirect(Refused(ctx, exportErr), back)
		}
		// An empty source, whichever kind says it of nothing, is no copy and no failed save;
		// a source whose every object failed to read says that, not the empty warning.
		if len(raw) == 0 {
			text := ctx.T("export.empty")
			if left != nil {
				text = ctx.Tf("export.leftout", left.Left, left.Err)
			}
			return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeWarning, Text: text}, back)
		}
		// A copy is an import by another door, and no import reads past the limit.
		if len(raw) > pim.MaxImportSize {
			return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeFailed, Text: importTooLarge(ctx)}, back)
		}
		var destPath, destName, destAccount string
		if isNew {
			path, err := p.Create(ctx.Request().Context(), dest, data.Name, data.Color, at, info.Components)
			if err != nil {
				message := err.Error()
				if errors.Is(err, dav.ErrNameTaken) {
					message = ctx.Tf("form.nametaken", data.Name)
				} else if errors.Is(err, dav.ErrPlaceDown) {
					message = placeDown(ctx, err)
				}
				return page(http.StatusUnprocessableEntity, message)
			}
			destPath = path
			destName = data.Name
			if err := pg.Show(ctx.Request().Context(), dest, path); err != nil {
				return ctx.NotifyRedirect(Refused(ctx, err), back)
			}
		} else {
			colls, err := p.Collections(ctx.Request().Context(), dest)
			if err != nil {
				return ctx.NotifyRedirect(Refused(ctx, err), back)
			}
			coll := dav.At(colls, at)
			// The guard compares paths, so it also refuses another account's identically-named
			// collection. A shared collection's alias spelling (store.PathOf's "~owner") is another
			// path for one physical collection and so slips past: copying through it rewrites the
			// same objects under the same UIDs and changes nothing.
			if coll == nil || !coll.Writable || !holds(*coll) || at == info.Path {
				return page(http.StatusUnprocessableEntity, ctx.T("form.destinationneeded"))
			}
			destPath, destName = at, coll.Name
		}
		destAccount = dest.Username()
		// The copy's page in the destination's account, left unnamed when it is the reader's own.
		object := ctx.Path(pg.Collection, destPath)
		if destAccount != source.Username() {
			object = web.AccountURL(object, destAccount)
		}
		// The hooks read the account off the context, so the destination's becomes the context's.
		ctx.Login = dest
		n, err := pg.Import(ctx, destPath, raw)
		pg.Forget(destAccount)
		if pim.ImportAnswered(err) {
			// What was written before a refusal stays written, and the source is still there.
			return ctx.NotifyRedirect(ImportRefused(ctx, err), object)
		} else if err != nil {
			return err
		}
		// The copy lands on its own page, named and counted; the source's page is one step away.
		g := web.GlobalRenderData{Lang: ctx.PageLanguage()}
		kind, key := web.NoticeDone, "notice.collectioncopied"
		args, marked := []any{g.Num(n), destName}, []any{g.Num(n), web.NoticeLink(destName, object)}
		if left != nil {
			kind, key = web.NoticeWarning, "notice.collectioncopiedleft"
			args = append(args, left.Left, left.Err)
			marked = append(marked, left.Left, template.HTMLEscapeString(left.Err.Error()))
		}
		ctx.Notify(web.Notice{
			Kind:    kind,
			Text:    ctx.Tf(key, args...),
			Markup:  template.HTML(ctx.Tf(key, marked...)),
			Actions: []*web.NoticeAction{{Label: ctx.T("collection.deleteafter"), Path: back}},
		})
		return ctx.FoundRedirect(object)
	}
}

// Section is one of a kind's lists: a calendar's events, its tasks or its journal, or the contacts.
type Section struct {
	// For names the section on a link to a collection's page; the kind's first has none.
	For string
	// List is the route of its list, Label the locale key of its name.
	List, Label string
	// Kind names the objects it lists in the locale keys that count them: "events", "tasks".
	Kind string
	// Holds says whether a collection of these components shows there.
	Holds func(components []string) bool
}

// Page is what a collection's own page needs from its kind; Collection is its route.
type Page struct {
	Collection string
	// Sections are the kind's lists, the first where a collection that shows in none of them goes.
	Sections []Section
	// Field is the list parameter that narrows to one collection.
	Field  string
	Ext    string
	Lookup func(ctx *web.Context, path string) (dav.Collection, error)
	// Count is how many objects of a section's kind the collection holds.
	Count  func(ctx *web.Context, info dav.Collection, kind string) (int, error)
	Forget func(username string)
	// Show ticks a just-accepted collection among those the account sees.
	Show func(ctx context.Context, l *alborz.Login, path string) error
	// Import writes an uploaded file's objects and counts them; Export renders the collection, or Range, as one file.
	Import func(ctx *web.Context, path string, raw []byte) (int, error)
	// Create makes a collection of the kind for an import that asked for a new one.
	Create func(ctx *web.Context, list, name, place string) (string, error)
	Export func(ctx *web.Context, path string, from, to time.Time) ([]byte, error)
	// Rail is the section's rail for the list the page returns to.
	Rail func(ctx *web.Context, list string) (Rail, error)
}

// section is the list the page was opened from when the collection shows there, else the first it shows in:
// "for" chooses among the kind's sections and names no address.
func (pg Page) section(ctx *web.Context, components []string) Section {
	asked, first := ctx.QueryParam("for"), -1
	for i, s := range pg.Sections {
		if !s.Holds(components) {
			continue
		}
		if s.For == asked {
			return s
		}
		if first < 0 {
			first = i
		}
	}
	return pg.Sections[max(first, 0)]
}

// pageOf is the collection's page as the request reached it.
func (pg Page) pageOf(ctx *web.Context, path string) string {
	return ctx.Path(pg.Collection, path) + pg.query(ctx)
}

// query is what a collection's page and its actions carry: the account, the section and the page it was opened from.
func (pg Page) query(ctx *web.Context) string {
	q := url.Values{}
	for name, value := range map[string]string{"account": ctx.URLAccount(), "for": ctx.QueryParam("for"), "next": ctx.NextOr("")} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return web.QueryPath("", q)
}

// listOf is the section's list as the page was opened from it, no longer narrowed to the collection; opened
// from elsewhere, the list in the collection's account.
// narrowed is list with one collection in view, in the account that keeps it, so the rail marks that row.
func (pg Page) narrowed(list, account, path string) string {
	q := url.Values{pg.Field: {dav.CanonicalCollectionPath(path)}}
	if account != "" {
		q.Set("account", account)
	}
	return web.QueryPath(list, q)
}

func (pg Page) listOf(ctx *web.Context, s Section) string {
	list, next := ctx.Path(s.List), ctx.NextOr("")
	for _, from := range []string{next, web.ReturnOf(next)} {
		if u, err := url.Parse(from); err == nil && u.Path == list {
			return Widened(from, pg.Field)
		}
	}
	return ctx.AccountPath(list)
}

// held states what the collection holds, kind by kind: holds is what the section in lists of it, also each
// kind it holds besides. A server that would not say leaves holds empty.
func (pg Page) held(ctx *web.Context, info dav.Collection, in Section) (holds string, also []string, empty bool) {
	empty = true
	for _, s := range pg.Sections {
		if s.Kind != in.Kind && !s.Holds(info.Components) {
			continue
		}
		n, err := pg.Count(ctx, info, s.Kind)
		if err != nil {
			ctx.Logger().Printf("failed to count the %s of %s: %v", s.Kind, info.Path, err)
			return "", nil, false
		}
		empty = empty && n == 0
		switch {
		case s.Kind == in.Kind && n == 0:
			holds = ctx.T("collection.no" + s.Kind)
		case s.Kind == in.Kind:
			holds = ctx.Tf("collection."+s.Kind, n)
		case n > 0:
			also = append(also, ctx.Tf("collection."+s.Kind, n))
		}
	}
	return holds, also, empty
}

// LookupCollection opens a kind's collections and returns the named collection.
func LookupCollection[C any](ctx *web.Context, path string, open func(context.Context, *alborz.Login) (C, []dav.Collection, error)) (dav.Collection, error) {
	_, collections, err := open(ctx.Request().Context(), ctx.Login)
	if err != nil {
		return dav.Collection{}, err
	}
	info := dav.At(collections, path)
	if info == nil {
		return dav.Collection{}, alborz.NotFound("notfound.collection")
	}
	return *info, nil
}

// Handle is the collection's own page; renaming and recolouring are a PROPPATCH.
func (pg Page) Handle(p *dav.Provider) func(*web.Context) error {
	return func(ctx *web.Context) error {
		collPath := pg.collectionPath(ctx)
		offer, err := pg.offer(ctx, p, collPath, ctx.Login.Username())
		if err != nil {
			return err
		}
		// An unanswered invitation is not yet a collection: its page is the invitation.
		if offer != nil && offer.State != "accepted" {
			list := ctx.Path(offer.section.List)
			rail, err := pg.Rail(ctx, list)
			if err != nil {
				return err
			}
			return ctx.Render(http.StatusOK, "pim/collection", &CollectionRenderData{
				PageData: *web.NewPageData(ctx, offer.Name, rail),
				Name:     offer.Name, Collection: pg.Collection, ListHref: list, BackLabel: ctx.T(offer.section.Label),
				Account: ctx.Login.Username(), Offer: offer,
			})
		}
		data, err := pg.data(ctx, p, collPath)
		if err != nil {
			return err
		}
		data.Offer = offer

		if ctx.Request().Method == http.MethodPost {
			if data.SharedBy != "" {
				return web.NewError(http.StatusForbidden, "the collection is its owner's to change")
			}
			// What the form changed is what it sends that differs from what it showed; the rest stays as stored.
			drawn := shownCollection{Name: data.Name, Color: data.Color}
			if shown, err := web.DecodeForm(ctx, "shown", &drawn, "the form's shown collection does not decode"); err != nil {
				return err
			} else if shown {
				data.Shown = ctx.FormValue("shown")
			}
			name := strings.TrimSpace(ctx.FormValue("name"))
			data.Name, data.Color = name, ctx.FormValue("color")
			if name == "" {
				return web.RenderRefused(ctx, "pim/collection", data, ctx.T("form.nameneeded"))
			}
			var renamed, recoloured *string
			if name != drawn.Name {
				renamed = &name
			}
			if data.Color != drawn.Color {
				recoloured = &data.Color
			}
			rc := ctx.Request().Context()
			if renamed != nil || recoloured != nil {
				if err := p.Kind.Change(rc, p.HTTPClient(rc, ctx.Login), dav.Base(), collPath, renamed, recoloured); err != nil {
					return web.RenderRefused(ctx, "pim/collection", data, err.Error())
				}
			}
			pg.Forget(ctx.Login.Username())
			// The page is what was edited.
			return ctx.QuietRedirect(pg.pageOf(ctx, collPath))
		}
		return ctx.Render(http.StatusOK, "pim/collection", data)
	}
}

// shownCollection is what the collection form shows.
type shownCollection struct{ Name, Color string }

func (pg Page) data(ctx *web.Context, p *dav.Provider, collPath string) (*CollectionRenderData, error) {
	info, err := pg.Lookup(ctx, collPath)
	if err != nil {
		return nil, err
	}
	section := pg.section(ctx, info.Components)
	list := ctx.Path(section.List)
	rail, err := pg.Rail(ctx, list)
	if err != nil {
		return nil, err
	}
	// The rail marks the collection the page is of.
	for i := range rail.Items {
		rail.Items[i].Only = rail.Items[i].Path == info.Path && rail.Items[i].Account == ctx.Login.Username()
	}
	sharing, err := pg.sharing(ctx, p, info)
	if err != nil {
		return nil, err
	}
	shown, err := json.Marshal(shownCollection{Name: info.Name, Color: info.Color})
	if err != nil {
		return nil, err
	}
	var place, host string
	if src, err := p.SourceOf(ctx.Request().Context(), ctx.Login, info.Path); err == nil {
		place, host = src.ID, placeHost(ctx, src)
	}
	holds, also, empty := pg.held(ctx, info, section)
	return &CollectionRenderData{
		Place:       place,
		Host:        host,
		PageData:    *web.NewPageData(ctx, info.Name, rail),
		Name:        info.Name,
		Color:       info.Color,
		Shown:       string(shown),
		Path:        info.Path,
		Account:     ctx.Login.Username(),
		Holds:       holds,
		Also:        also,
		Empty:       empty,
		Collection:  pg.Collection,
		Query:       template.URL(pg.query(ctx)),
		For:         section.For,
		ListHref:    list,
		BackLabel:   ctx.T(section.Label),
		Ext:         pg.Ext,
		OffersRange: pg.Ext == ".ics",
		Feed:        info.Feed,
		SharedBy:    info.SharedBy,
		Writable:    info.Writable,
		Sharing:     sharing,
	}, nil
}

// ImportBodySize bounds an import's upload: the file and the form around it.
const ImportBodySize = pim.MaxImportSize + web.FormFieldsSize

func importTooLarge(ctx *web.Context) string { return ctx.Tf("import.toolarge", pim.MaxImportSize>>20) }

func (pg Page) collectionPath(ctx *web.Context) string {
	return dav.CanonicalCollectionPath(ctx.Param("path"))
}

// HandleImportTooLarge answers an upload past the limit on the collection it was sent to.
func (pg Page) HandleImportTooLarge(ctx *web.Context) error {
	return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeFailed, Text: importTooLarge(ctx)}, pg.pageOf(ctx, pg.collectionPath(ctx)))
}

// HandleImport writes an uploaded file into the collection.
func (pg Page) HandleImport(ctx *web.Context) error {
	collPath := pg.collectionPath(ctx)
	if _, err := pg.Lookup(ctx, collPath); err != nil {
		return err
	}
	back := pg.pageOf(ctx, collPath)
	file, err := ctx.FormFile("file")
	if err == nil && file.Size() > pim.MaxImportSize {
		return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeFailed, Text: importTooLarge(ctx)}, back)
	}
	if err != nil {
		return web.NewError(http.StatusBadRequest, "no file was sent")
	}
	raw, err := io.ReadAll(file.Open())
	if err != nil {
		return err
	}
	if err := pg.importRaw(ctx, collPath, raw); pim.ImportAnswered(err) {
		return ctx.NotifyRedirect(ImportRefused(ctx, err), back)
	} else if err != nil {
		return err
	}
	return ctx.FoundRedirect(back)
}

// fetchAddress reads a calendar from an address once, unlike a subscription; webcal: is https:.
func fetchAddress(ctx *web.Context, client *http.Client, address string) ([]byte, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, errors.New(ctx.Tf("import.notaddress", address))
	}
	if u.Scheme == "webcal" {
		u.Scheme = "https"
	}
	resp, err := client.Get(u.String())
	if err != nil {
		return nil, errors.New(ctx.Tf("import.fetchfailed", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(ctx.Tf("import.fetchfailed", resp.Status))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, pim.MaxImportSize+1))
	if err != nil {
		return nil, errors.New(ctx.Tf("import.fetchfailed", err))
	}
	if len(raw) > pim.MaxImportSize {
		return nil, errors.New(importTooLarge(ctx))
	}
	return raw, nil
}

// newPrefix marks a new collection per file as destination, in the place that follows.
const newPrefix = "new:"

type importFile struct {
	name string
	raw  []byte
}

const maxBundleFiles = 200

// An upload can inflate a thousandfold, and every file is held in memory until the last is imported.
const maxBundleSize = 4 * pim.MaxImportSize

// importFiles reads a zip as each file of the kind inside it; anything else is itself.
func (pg Page) importFiles(ctx *web.Context, name string, raw []byte) ([]importFile, error) {
	if !bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		return []importFile{{name, raw}}, nil
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, errors.New(ctx.Tf("import.notzip", err))
	}
	var out []importFile
	size := 0
	for _, f := range z.File {
		if f.FileInfo().IsDir() || f.UncompressedSize64 == 0 || !strings.EqualFold(path.Ext(f.Name), pg.Ext) {
			continue
		}
		if len(out) == maxBundleFiles {
			return nil, errors.New(ctx.Tf("import.zipfiles", maxBundleFiles))
		}
		r, err := f.Open()
		if err != nil {
			return nil, errors.New(ctx.Tf("import.zipentry", f.Name, err))
		}
		body, err := io.ReadAll(io.LimitReader(r, pim.MaxImportSize+1))
		r.Close()
		if err != nil {
			return nil, errors.New(ctx.Tf("import.zipentry", f.Name, err))
		}
		if len(body) > pim.MaxImportSize {
			return nil, errors.New(ctx.Tf("import.ziplarge", f.Name, pim.MaxImportSize>>20))
		}
		if size += len(body); size > maxBundleSize {
			return nil, errors.New(ctx.Tf("import.zipsize", maxBundleSize>>20))
		}
		out = append(out, importFile{f.Name, body})
	}
	return out, nil
}

// collectionName is the file's X-WR-CALNAME, else its file name.
func collectionName(f importFile) string {
	for line := range strings.SplitSeq(string(f.raw), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "X-WR-CALNAME:"); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return strings.TrimSuffix(path.Base(f.name), path.Ext(f.name))
}

// importMany brings each file into a new collection in place, or all into the chosen one, with one notice.
func (pg Page) importMany(ctx *web.Context, list string, files []importFile, place string, isNew bool, collPath string) (string, error) {
	// Every file is checked before anything is made, so a bad one leaves no empty collection behind.
	begins := map[string]string{".ics": "BEGIN:VCALENDAR", ".vcf": "BEGIN:VCARD"}[pg.Ext]
	for _, f := range files {
		if !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(string(f.raw), "\ufeff")), begins) {
			return "", &pim.UnreadableError{Err: fmt.Errorf(ctx.T("import.notkind"), f.name, pg.Ext)}
		}
	}
	objects, collections, written := 0, 0, ""
	for _, f := range files {
		target := collPath
		if isNew {
			var err error
			if target, err = pg.createFree(ctx, list, collectionName(f), place); err != nil {
				return "", err
			}
			collections++
		}
		n, err := pg.Import(ctx, target, f.raw)
		if err != nil {
			return "", &fileError{f.name, err}
		}
		objects, written = objects+n, target
	}
	pg.Forget(ctx.Login.Username())
	if !isNew {
		collections = 1
	}
	g := web.GlobalRenderData{Lang: ctx.PageLanguage()}
	ctx.PutNotice(fmt.Sprintf(ctx.T("import.bundle"+strings.TrimPrefix(pg.Ext, ".")), g.Num(collections), g.Num(objects)))
	// One collection written is the one the reader wants to see; several leave the list to show them.
	if collections > 1 {
		return "", nil
	}
	return written, nil
}

// createFree makes the collection under name, or the first free "name 2", "name 3".
func (pg Page) createFree(ctx *web.Context, list, name, place string) (string, error) {
	if name == "" {
		name = ctx.T("import.untitled")
	}
	for i := 1; ; i++ {
		try := name
		if i > 1 {
			try = fmt.Sprintf("%s %d", name, i)
		}
		p, err := pg.Create(ctx, list, try, place)
		if !errors.Is(err, dav.ErrNameTaken) || i == dav.MaxCreateAttempts {
			return p, err
		}
	}
}

func (pg Page) importRaw(ctx *web.Context, collPath string, raw []byte) error {
	n, err := pg.Import(ctx, collPath, raw)
	// What was written before a refusal stays written.
	pg.Forget(ctx.Login.Username())
	if err != nil {
		return err
	}
	if n == 0 {
		ctx.Notify(web.Notice{Kind: web.NoticeWarning, Text: ctx.T("import.nothing")})
	} else {
		ctx.PutNotice(ctx.Tf("import."+strings.TrimPrefix(pg.Ext, "."), n))
	}
	return nil
}

// fileError names the file of a bundle an import stopped at.
type fileError struct {
	name string
	err  error
}

func (e *fileError) Error() string { return e.name + ": " + e.err.Error() }
func (e *fileError) Unwrap() error { return e.err }

// LeftOut tells the reader how many objects an export left out, and why; any other error is returned.
func LeftOut(ctx *web.Context, err error) error {
	var left *pim.LeftOutError
	if !errors.As(err, &left) {
		return err
	}
	ctx.Logger().Printf("export: %v", left)
	ctx.Notify(web.Notice{Kind: web.NoticeWarning, Text: ctx.Tf("export.leftout", left.Left, left.Err)})
	return nil
}

// ImportRefused is a failed notice for an import the file or the server stopped.
func ImportRefused(ctx *web.Context, err error) web.Notice {
	return web.Notice{Kind: web.NoticeFailed, Text: ImportRefusal(ctx, err)}
}

// ImportRedirect reports a completed object import and returns to its list.
// It is shared by mail attachment filing so every importer treats parser and
// server refusals, empty imports, and successful counts alike.
func ImportRedirect(ctx *web.Context, err error, count int, key, to string) error {
	if pim.ImportAnswered(err) {
		return ctx.NotifyRedirect(ImportRefused(ctx, err), to)
	}
	if err != nil {
		return err
	}
	if count == 0 {
		ctx.Notify(web.Notice{Kind: web.NoticeWarning, Text: ctx.T("import.nothing")})
	} else {
		ctx.PutNotice(ctx.Tf(key, count))
	}
	return ctx.FoundRedirect(to)
}

// ImportRefusal says why an import ImportAnswered stopped: an unreadable file with the parser's reason,
// a server's refusal as any write's with how much was saved before it; a bundle names the file.
func ImportRefusal(ctx *web.Context, err error) string {
	var file *fileError
	var unreadable *pim.UnreadableError
	var partly *pim.PartlySavedError
	switch {
	case errors.As(err, &file):
		return file.name + ": " + ImportRefusal(ctx, file.err)
	case errors.As(err, &partly):
		// Objects of a kind the calendar does not hold are named together, not one by one.
		if line, named := kindsLeftOut(ctx, partly.Err); named {
			return ctx.Tf("import.partly", partly.Saved, partly.Total, line)
		}
		if partly.Saved == 0 && !errors.As(partly.Err, &unreadable) {
			return Refusal(ctx, partly.Err)
		}
		if errors.Is(err, dav.ErrScaleUnlisted) {
			return ctx.Tf("import.partly", partly.Saved, partly.Total, ctx.T("form.repeatscale"))
		}
		return ctx.Tf("import.partly", partly.Saved, partly.Total, partly.Err)
	case errors.As(err, &unreadable):
		return fmt.Sprintf(ctx.T("import.unreadable"), unreadable.Err)
	case errors.Is(err, pim.ErrTooLarge):
		return importTooLarge(ctx)
	case errors.Is(err, dav.ErrPlaceDown):
		return placeDown(ctx, err)
	}
	return Refusal(ctx, err)
}

// kindsLeftOut gathers the refusals of objects whose kind the calendar does not hold into one line
// naming each kind and how many; false when no refusal is of that kind. The rest keep their own line.
func kindsLeftOut(ctx *web.Context, err error) (string, bool) {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return "", false
	}
	var words = map[string]string{
		ical.CompEvent:   "import.kindevents",
		ical.CompToDo:    "import.kindtasks",
		ical.CompJournal: "import.kindentries",
	}
	counts := map[string]int{}
	var rest []string
	for _, one := range joined.Unwrap() {
		if unsupported, ok := errors.AsType[*calendar.UnsupportedKindError](one); ok {
			counts[unsupported.Kind]++
			continue
		}
		rest = append(rest, one.Error())
	}
	if len(counts) == 0 {
		return "", false
	}
	var lines []string
	for _, kind := range []string{ical.CompEvent, ical.CompToDo, ical.CompJournal} {
		if n := counts[kind]; n > 0 {
			lines = append(lines, ctx.Tf("import.wrongkind", n, ctx.T(words[kind])))
		}
	}
	lines = append(lines, rest...)
	return strings.Join(lines, "; "), true
}

// placeDown says that a new collection's place has no home: which server did not answer and why, where known.
func placeDown(ctx *web.Context, err error) string {
	if down, ok := errors.AsType[alborz.UpstreamError](err); ok {
		return ctx.Unanswered(down)
	}
	return ctx.T("form.placedown")
}

// ImportData is the section's import page.
type ImportData struct {
	web.PageData[Rail]
	Section       string
	Title         string
	Key           string
	Ext           string
	Hint          string
	Groups        []dav.Group
	Account, Path string
	// Address says a calendar can also import from a webcal: link; URL is what it holds.
	Address bool
	URL     string
}

// HandleImportPage is the section's import page, reached from the rail of list, a route; any writable collection
// may receive. over answers an upload past the limit on the page.
func (pg Page) HandleImportPage(p *dav.Provider, list, section, title, hint, key string, address bool) (page, over func(*web.Context) error) {
	build := func(ctx *web.Context) (*ImportData, error) {
		rail, err := pg.Rail(ctx, ctx.Path(list))
		if err != nil {
			return nil, err
		}
		var groups []dav.Group
		for _, coll := range rail.Items {
			account := coll.Account
			if !coll.Writable {
				continue
			}
			if account == "" {
				account = ctx.Login.Username()
			}
			i := len(groups) - 1
			if i < 0 || groups[i].Account != account {
				groups = append(groups, dav.Group{Account: account})
				i++
			}
			groups[i].Collections = append(groups[i].Collections, coll)
		}
		// A new collection per file is a destination too, first in each account's group.
		for _, place := range Places(ctx, p) {
			var news []dav.Collection
			for _, at := range place.Collections {
				news = append(news, dav.Collection{Path: newPrefix + at.Path, Name: fmt.Sprintf(ctx.T("import.newon"), at.Name)})
			}
			i := slices.IndexFunc(groups, func(g dav.Group) bool { return g.Account == place.Account })
			if i < 0 {
				groups = append(groups, dav.Group{Account: place.Account})
				i = len(groups) - 1
			}
			groups[i].Collections = append(news, groups[i].Collections...)
		}
		data := &ImportData{
			PageData: *web.NewPageData(ctx, ctx.T(title), rail),
			Section:  ctx.T(section),
			Title:    ctx.T(title),
			Key:      key,
			Ext:      pg.Ext,
			Hint:     ctx.T(hint),
			Groups:   groups,
			Account:  ctx.Login.Username(),
			Address:  address,
			URL:      ctx.QueryParam("url"),
		}
		if ctx.URLAccount() != "" {
			data.Account = ctx.URLAccount()
		}
		return data, nil
	}
	over = func(ctx *web.Context) error {
		data, err := build(ctx)
		if err != nil {
			return err
		}
		data.Refused(importTooLarge(ctx))
		return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
	}
	page = func(ctx *web.Context) error {
		data, err := build(ctx)
		if err != nil {
			return err
		}
		if ctx.Request().Method != http.MethodPost {
			return ctx.Render(http.StatusOK, "pim/import", data)
		}
		acct, collPath, ok := strings.Cut(ctx.FormValue("collection"), "|")
		login := ctx.LoginFor(acct)
		if !ok || login == nil {
			data.Refused(ctx.T("form.destinationneeded"))
			return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
		}
		data.Account, data.Path = acct, collPath
		var raw []byte
		name := ""
		if data.URL = strings.TrimSpace(ctx.FormValue("url")); address && data.URL != "" {
			raw, err = fetchAddress(ctx, ctx.Server.Outgoing.Remote(alborz.RoundTripTimeout), data.URL)
			if err != nil {
				data.Refused(err.Error())
				return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
			}
		} else {
			file, err := ctx.FormFile("file")
			if err != nil {
				data.Refused(ctx.T("form.fileneeded"))
				return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
			}
			if file.Size() > pim.MaxImportSize {
				data.Refused(importTooLarge(ctx))
				return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
			}
			if raw, err = io.ReadAll(file.Open()); err != nil {
				return err
			}
			name = file.Filename
		}
		// The page's hooks read the account off the context, so the chosen account becomes the context's.
		ctx.Login = login
		files, err := pg.importFiles(ctx, name, raw)
		if err != nil {
			data.Refused(err.Error())
			return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
		}
		narrowed := func(target string) error {
			if target == "" {
				return ctx.FoundRedirect(ctx.URL(list))
			}
			return ctx.FoundRedirect(pg.narrowed(ctx.Path(list), acct, target))
		}
		if place, isNew := strings.CutPrefix(collPath, newPrefix); isNew || len(files) > 1 {
			written, err := pg.importMany(ctx, ctx.Path(list), files, place, isNew, collPath)
			if pim.ImportAnswered(err) {
				data.Refused(ImportRefusal(ctx, err))
				return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
			} else if err != nil {
				return err
			}
			return narrowed(written)
		}
		if err := pg.importRaw(ctx, collPath, raw); pim.ImportAnswered(err) {
			// A file that is not what it claims answers on the form, where another can be picked.
			data.Refused(ImportRefusal(ctx, err))
			return ctx.Render(http.StatusUnprocessableEntity, "pim/import", data)
		} else if err != nil {
			return err
		}
		return narrowed(collPath)
	}
	return page, over
}

// HandleExport sends the collection as one file; a date range narrows a calendar.
func (pg Page) HandleExport(ctx *web.Context) error {
	collPath := pg.collectionPath(ctx)
	info, err := pg.Lookup(ctx, collPath)
	if err != nil {
		return err
	}
	var from, to time.Time
	for _, bound := range []struct {
		name string
		into *time.Time
	}{{"from", &from}, {"to", &to}} {
		if v := ctx.QueryParam(bound.name); v != "" {
			t, err := time.Parse("2006-01-02", v)
			if err != nil {
				return web.NewError(http.StatusBadRequest, err)
			}
			*bound.into = t
		}
	}
	if !to.IsZero() {
		// The form names the last day; the range ends after it.
		to = to.AddDate(0, 0, 1)
	}
	body, err := pg.Export(ctx, collPath, from, to)
	if errors.Is(err, pim.ErrNothingToExport) {
		return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeWarning, Text: ctx.T("export.empty")}, pg.pageOf(ctx, collPath))
	}
	if err := LeftOut(ctx, err); err != nil {
		return err
	}
	if len(body) == 0 {
		return ctx.FoundRedirect(pg.pageOf(ctx, collPath))
	}
	name := info.Name
	if name == "" {
		name = "export"
	}
	return Download(ctx, name+pg.Ext, body)
}

// HandleExportAll zips every readable collection of the section whose list is the route list.
func (pg Page) HandleExportAll(list, filename string) func(*web.Context) error {
	return func(ctx *web.Context) error {
		rail, err := pg.Rail(ctx, ctx.Path(list))
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		taken := map[string]int{}
		var left pim.LeftOutError
		for _, coll := range rail.Items {
			account := coll.Account
			if account != "" && account != ctx.Login.Username() {
				continue
			}
			body, err := pg.Export(ctx, coll.Path, time.Time{}, time.Time{})
			if out, ok := errors.AsType[*pim.LeftOutError](err); ok {
				left.Left, left.Err, err = left.Left+out.Left, errors.Join(left.Err, fmt.Errorf("%s: %w", coll.Name, out.Err)), nil
			}
			if errors.Is(err, pim.ErrNothingToExport) || (err == nil && len(body) == 0) {
				continue
			}
			if err != nil {
				return err
			}
			// Two collections of one name are two files.
			name := strings.ReplaceAll(path.Base(strings.ReplaceAll(coll.Name, "\\", "/")), ":", "")
			if name == "/" || name == "." || name == ".." {
				name = "export"
			}
			if taken[name]++; taken[name] > 1 {
				name = fmt.Sprintf("%s %d", name, taken[name])
			}
			w, err := z.CreateHeader(&zip.FileHeader{Name: name + pg.Ext, Method: zip.Deflate, Modified: time.Now()})
			if err != nil {
				return err
			}
			if _, err := w.Write(body); err != nil {
				return err
			}
		}
		if err := z.Close(); err != nil {
			return err
		}
		if left.Left > 0 {
			if err := LeftOut(ctx, &left); err != nil {
				return err
			}
		}
		return Download(ctx, filename, buf.Bytes())
	}
}

// HandleDelete removes the collection and everything in it; the page above states what, kind by kind.
func (pg Page) HandleDelete(p *dav.Provider) func(*web.Context) error {
	return func(ctx *web.Context) error {
		collPath := pg.collectionPath(ctx)
		info, err := pg.Lookup(ctx, collPath)
		if err != nil {
			return err
		}
		rc := ctx.Request().Context()
		c, err := webdav.NewClient(p.HTTPClient(rc, ctx.Login), dav.Base().String())
		if err != nil {
			return err
		}
		back := func() error { return ctx.FoundRedirect(pg.pageOf(ctx, collPath)) }
		if err := c.RemoveAll(rc, collPath); err != nil {
			ctx.Notify(web.Notice{Kind: web.NoticeFailed,
				Text: fmt.Sprintf(ctx.T("notice.collectiondeletefailed"), info.Name)})
			return back()
		}
		pg.Forget(ctx.Login.Username())
		// A 2xx is not taken as proof; listing again shows what the reader will see.
		if _, err := pg.Lookup(ctx, collPath); err == nil {
			ctx.Notify(web.Notice{Kind: web.NoticeFailed,
				Text: fmt.Sprintf(ctx.T("notice.collectionnotdeleted"), info.Name)})
			return back()
		}
		done := "notice.collectiondeleted"
		if info.SharedBy != "" {
			done = "notice.shareleft"
		}
		return ctx.NoticeRedirect(fmt.Sprintf(ctx.T(done), info.Name), pg.listOf(ctx, pg.section(ctx, info.Components)))
	}
}
