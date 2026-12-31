package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"uuid"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/calsys"
	"git.mehdix.org/alborz/internal/dates"
	"git.mehdix.org/alborz/pim"
	"git.mehdix.org/alborz/pim/contacts"
	"git.mehdix.org/alborz/pim/dav"
	pimweb "git.mehdix.org/alborz/pim/web"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/carddav"
)

type AddressObjectRenderData struct {
	pimweb.ObjectRenderData
	// Modified is REV, else the server's last-modified; vCard has no property for creation.
	Modified      time.Time
	AddressObject contacts.AddressObject
	Birthday      string
	BirthdayDate  time.Time
	// Dates are the card's dates beside its birthday.
	Dates []CardDate
	// In are the groups naming this contact, Groups the others.
	In     []contacts.AddressObject
	Groups []contacts.AddressObject
	// ZoneNow is what an add-on says of the card's TZ at this moment, such as the time there; empty for nothing.
	ZoneNow string
}

// CardDate is a date of a card as its page shows it: Day where the card names a year, else Written,
// the date as a vCard writes one without (RFC 6350 4.3.1).
type CardDate struct {
	Occasion string
	Day      time.Time
	Written  string
}

type UpdateAddressObjectRenderData struct {
	pimweb.EditRenderData[carddav.AddressObject]
	Card     vcard.Card
	Name     string
	Birthday dates.Field
	// Photo is the card's current picture, shown beside its replacement.
	Photo string
}

// Beyond this the answer is no rather than a slow yes.
const photoMaxUpload = 12 << 20

// photoBodySize bounds a contact's form: its fields and the photo.
const photoBodySize = photoMaxUpload + web.MaxFormSize

var errPhotoTooLarge = errors.New("carddav: photo over the upload limit")

// photoTooLarge answers a contact form past its limit: the fields did not arrive, so it opens again on what the server holds.
func photoTooLarge(ctx *web.Context) error {
	return ctx.NotifyRedirect(web.Notice{Kind: web.NoticeFailed, Text: ctx.T("form.phototoolarge")}, ctx.Request().URL.String())
}

func applyPhoto(ctx *web.Context, card vcard.Card) error {
	file, err := ctx.FormFile("photo")
	if err != nil || file.Size() == 0 {
		return nil
	}
	if file.Size() > photoMaxUpload {
		return errPhotoTooLarge
	}
	return contacts.SetPhoto(card, file.Open())
}

func (p *plugin) contact(ctx *web.Context) error {
	path := ctx.Param("path")

	c, addressBooks, err := p.Open(ctx.Request().Context(), ctx.Login)
	if err != nil {
		return err
	}
	addressBook := dav.Holding(addressBooks, "", path)
	if addressBook == nil {
		return alborz.NotFound("notfound.contact")
	}

	multiGet := carddav.AddressBookMultiGet{
		DataRequest: carddav.AddressDataRequest{
			AllProp: true,
		},
	}
	aos, err := c.MultiGetAddressBook(ctx.Request().Context(), path, &multiGet)
	if err != nil {
		if code, _ := webdav.HTTPErrorCode(err); code == http.StatusNotFound {
			return alborz.NotFound("notfound.contact")
		}
		return fmt.Errorf("failed to query CardDAV address: %v", err)
	}
	if len(aos) == 0 {
		return alborz.NotFound("notfound.contact")
	}
	if len(aos) != 1 {
		return fmt.Errorf("expected exactly one address object with path %q, got %v", path, len(aos))
	}
	ao := &aos[0]
	if ao.Card == nil {
		return fmt.Errorf("%w: %s", alborz.ErrUnreadable, path)
	}

	rail, err := p.bookRail(ctx)
	if err != nil {
		return err
	}
	list, err := p.contactList(ctx)
	if err != nil {
		return err
	}
	// A contact says nothing about its groups; the groups are read to find them.
	object := contacts.AddressObject{AddressObject: ao}
	var in, rest []contacts.AddressObject
	for _, g := range list.Groups {
		if slices.Contains(g.Members(), object.UID()) {
			in = append(in, g)
		} else {
			rest = append(rest, g)
		}
	}
	// A date is a day wherever the reader is, so it is midnight in the reader's zone.
	day := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, web.UserLocation(ctx))
	}
	// A birthday with no date stays zero and is shown as written. The day is the one the card's calendar
	// gives it, so a date counted in a calendar of its own is shown on the day it lands on.
	birthday, _ := time.Parse("2006-01-02", contacts.Birthday(ao.Card))
	if !birthday.IsZero() {
		birthday = day(birthday.Date())
	}
	var others []CardDate
	for _, date := range contacts.Dates(ao.Card) {
		switch {
		case date.Occasion == contacts.Birth:
		case date.Year == 0:
			others = append(others, CardDate{Occasion: pimweb.Occasion(ctx, date), Written: fmt.Sprintf("--%02d%02d", date.Month, date.Day)})
		default:
			if at := date.LandsOn(); !at.IsZero() {
				others = append(others, CardDate{Occasion: pimweb.Occasion(ctx, date), Day: day(at.Date())})
			}
		}
	}
	data := &AddressObjectRenderData{
		ObjectRenderData: pimweb.NewObjectRenderData(ctx, contacts.AddressObject{AddressObject: ao}.DisplayName(), rail, addressBook,
			p.DAV.Authors(object.Path, ctx.Login.Username()), cmp.Or(ctx.From(), web.QueryPath(ctx.Path("contacts.list"), web.ReadListState(ctx).Keep(contactListParams...))), "", web.Neighbours{}),
		In:            in,
		Groups:        rest,
		AddressObject: contacts.AddressObject{AddressObject: ao},
		Birthday:      contacts.Birthday(ao.Card),
		BirthdayDate:  birthday,
		Dates:         others,
		Modified:      contacts.Modified(ao),
	}
	if err := web.Extended(ctx, data); err != nil {
		return err
	}
	return ctx.Render(http.StatusOK, "contacts/contact", data)
}
func (p *plugin) updateContact(ctx *web.Context) error {
	addressObjectPath := ctx.Param("path")

	var err error
	var c *carddav.Client
	var addressBooks []dav.Collection
	var groups []dav.Group
	var ao *carddav.AddressObject
	var card vcard.Card

	var currentAddressBook *dav.Collection
	if addressObjectPath != "" {
		c, addressBooks, err = p.Open(ctx.Request().Context(), ctx.Login)
		if err != nil {
			return err
		}
		ao, err = contacts.GetObject(ctx.Request().Context(), c, addressObjectPath)
		if err != nil {
			if code, _ := webdav.HTTPErrorCode(err); code == http.StatusNotFound {
				return alborz.NotFound("notfound.contact")
			}
			return fmt.Errorf("failed to query CardDAV address: %w", err)
		}
		card = ao.Card
		currentAddressBook = dav.Holding(addressBooks, "", ao.Path)
	} else {
		// Pooled: the active account may have no address book while another does.
		groups, err = p.writableBookGroups(ctx)
		if err != nil {
			return err
		}
		card = make(vcard.Card)
		if ctx.QueryParam("kind") == "group" {
			card.SetKind(vcard.KindGroup)
		}
		currentAddressBook = pimweb.Preselected(ctx, groups)
	}

	if ctx.Request().Method == "POST" {
		if ao != nil {
			if ao.ETag, err = pimweb.Drawn(ctx, ao.ETag); err != nil {
				return err
			}
		}
		fn := ctx.FormValue("fn")
		emails := strings.Split(ctx.FormValue("emails"), ",")

		reject := func(message string) error {
			rail, err := p.bookRail(ctx)
			if err != nil {
				return err
			}
			return ctx.Render(http.StatusUnprocessableEntity, "contacts/contact-edit", &UpdateAddressObjectRenderData{
				EditRenderData: pimweb.NewEditRenderData(ctx, "", rail, groups, currentAddressBook, ao, message),
				Card:           card,
				Name:           fn,
				Birthday:       ctx.DateField("bday"),
				Photo:          card.PreferredValue(vcard.FieldPhoto),
			})
		}
		if strings.TrimSpace(fn) == "" {
			return reject(ctx.T("form.nameneeded"))
		}

		to := pim.Ref[*carddav.Client]{Client: c}
		creating := ao == nil
		if creating {
			to, err = pimweb.Destination(ctx, ctx.FormValue("addressbook"), p.Open, func(book dav.Collection) bool { return book.Writable })
			if errors.Is(err, pim.ErrNoDestination) {
				return reject(ctx.T("form.destinationneeded"))
			} else if err != nil {
				return err
			}
		}

		if _, ok := card[vcard.FieldVersion]; !ok {
			card.SetValue(vcard.FieldVersion, "4.0")
		}

		setPreferred(card, vcard.FieldFormattedName, fn)

		if fields := contacts.WithValues(card[vcard.FieldEmail], emails); len(fields) > 0 {
			card[vcard.FieldEmail] = fields
		} else {
			delete(card, vcard.FieldEmail)
		}
		if fields := contacts.WithValues(card[vcard.FieldTelephone], strings.Split(ctx.FormValue("tels"), ",")); len(fields) > 0 {
			card[vcard.FieldTelephone] = fields
		} else {
			delete(card, vcard.FieldTelephone)
		}

		setValue(card, vcard.FieldOrganization, strings.TrimSpace(ctx.FormValue("org")))
		setValue(card, vcard.FieldTitle, strings.TrimSpace(ctx.FormValue("title")))
		field := ctx.DateField("bday")
		var birthday string
		if !field.Empty() {
			day, err := field.Read(time.UTC)
			if err != nil {
				return reject(ctx.T("form.birthday"))
			}
			sys := calsys.Of(field.Calendar)
			if sys.Name() == calsys.Gregorian {
				birthday = day.Format("20060102")
			} else {
				y, m, d := sys.Date(day)
				birthday = fmt.Sprintf("%04d%02d%02d", y, m, d)
			}
		}
		setBirthday(card, birthday, field.Calendar)
		// TZ is an IANA name (RFC 6350 6.5.1); one the card holds already, an offset perhaps, is kept as
		// written, and so is any TZ when the form sent no field for it.
		params, err := ctx.FormParams()
		if err != nil {
			return err
		}
		if sent, ok := params["tz"]; ok && strings.TrimSpace(sent[0]) != card.PreferredValue(vcard.FieldTimezone) {
			tz := strings.TrimSpace(sent[0])
			// A new field: a VALUE=utc-offset parameter of the old one would mislabel the name.
			delete(card, vcard.FieldTimezone)
			if tz != "" {
				card.Add(vcard.FieldTimezone, &vcard.Field{Value: tz})
			}
			if _, err := time.LoadLocation(tz); tz != "" && (err != nil || tz == "Local") {
				return reject(ctx.T("form.timezone"))
			}
		}
		setValue(card, vcard.FieldURL, strings.TrimSpace(ctx.FormValue("url")))
		setValue(card, vcard.FieldNote, strings.TrimSpace(ctx.FormValue("note")))
		// CATEGORIES is a comma list (RFC 6350 6.7.1).
		var words []string
		for word := range strings.SplitSeq(ctx.FormValue("categories"), ",") {
			if word = strings.TrimSpace(word); word != "" {
				words = append(words, word)
			}
		}
		card.SetCategories(words)

		if err := applyPhoto(ctx, card); err != nil {
			switch {
			case errors.Is(err, errPhotoTooLarge):
				return reject(ctx.T("form.phototoolarge"))
			case errors.Is(err, contacts.ErrPhotoUnreadable):
				return reject(ctx.T("form.photounreadable"))
			}
			return err
		}

		// Free-form address goes in the street component; the others are kept.
		street := strings.TrimSpace(ctx.FormValue("adr"))
		if adr := card.Address(); adr != nil {
			if street == "" {
				delete(card, vcard.FieldAddress)
			} else {
				adr.StreetAddress = street
				card.SetAddress(adr)
			}
		} else if street != "" {
			card.AddAddress(&vcard.Address{StreetAddress: street})
		}

		id := uuid.New()
		if _, ok := card[vcard.FieldUID]; !ok {
			card.SetValue(vcard.FieldUID, contacts.UIDPrefix+id.String())
		}

		held, etag := "", ""
		if !creating {
			held, etag = ao.Path, ao.ETag
		}
		at, ifMatch, ifNoneMatch := pim.Target(to.Path, id.String()+".vcf", held, etag)
		made, err := to.Client.PutAddressObject(ctx.Request().Context(), at, card,
			&carddav.PutAddressObjectOptions{IfMatch: ifMatch, IfNoneMatch: ifNoneMatch})
		if err != nil {
			ctx.Notify(pimweb.Unsaved(ctx, err))
			return reject("")
		}
		// The reader just changed the books, so the next list must not answer from the cards held.
		p.ForgetNames(ctx.Login.Username())
		// The PUT answer carries only the path, so the card as written names the contact.
		named := contacts.AddressObject{AddressObject: &carddav.AddressObject{Path: made.Path, Card: card}}
		if creating {
			// A new contact opens its book, narrowed to it; a new group the group on the rail.
			target := pimweb.Narrowed(ctx, "contacts.list", "book", to.Account, to.Path)
			if named.IsGroup() {
				target = pimweb.Narrowed(ctx, "contacts.list", "group", to.Account, named.UID())
			}
			return pimweb.Landed(ctx, ctx.T("notice.contactcreated"), named.DisplayName(), ctx.Path("contacts.contact", named.Path), target, to.Account)
		}
		return pimweb.Saved(ctx, creating, ctx.T("notice.contactcreated"), named.DisplayName(), ctx.Path("contacts.contact", named.Path), ctx.Path("contacts.list"), to.Account)
	}

	// Map values evaluate eagerly; a missing object must not reach DisplayName.
	name := ""
	if ao != nil {
		name = contacts.AddressObject{AddressObject: ao}.DisplayName()
	}
	rail, err := p.bookRail(ctx)
	if err != nil {
		return err
	}
	// The day is asked for in the calendar the card counts it in, so an edit does not move it to the reader's.
	return ctx.Render(http.StatusOK, "contacts/contact-edit", &UpdateAddressObjectRenderData{
		EditRenderData: pimweb.NewEditRenderData(ctx, "", rail, groups, currentAddressBook, ao, ""),
		Card:           card,
		Name:           name,
		Birthday:       ctx.Dates().DayIn(contacts.Birthday(card), contacts.BirthdayCalendar(card)),
		Photo:          card.PreferredValue(vcard.FieldPhoto),
	})
}

func setPreferred(card vcard.Card, name, value string) {
	if field := card.Preferred(name); field != nil {
		field.Value = value
	} else {
		card.Add(name, &vcard.Field{Value: value})
	}
}

func setValue(card vcard.Card, name, value string) {
	if value == "" {
		delete(card, name)
		return
	}
	setPreferred(card, name, value)
}

// setBirthday writes the date with the calendar it is counted in, so a day of a calendar of its own
// comes round on that calendar's day each year, not on the Gregorian day it first landed on.
func setBirthday(card vcard.Card, value, calendar string) {
	if value == "" {
		delete(card, vcard.FieldBirthday)
		return
	}
	sys := calsys.Of(calendar)
	if field := card.Preferred(vcard.FieldBirthday); field != nil {
		field.Value = value
		setScale(field, sys)
		return
	}
	field := &vcard.Field{Value: value}
	if sys.Name() != calsys.Gregorian {
		field.Params = vcard.Params{"CALSCALE": {sys.RSCALE()}}
	}
	card.Add(vcard.FieldBirthday, field)
}

// setScale writes the calendar the date is counted in, leaving none for Gregorian, the calendar a property
// leaves out.
func setScale(field *vcard.Field, sys calsys.System) {
	if sys.Name() == calsys.Gregorian {
		delete(field.Params, "CALSCALE")
		return
	}
	if field.Params == nil {
		field.Params = vcard.Params{}
	}
	field.Params.Set("CALSCALE", sys.RSCALE())
}

// Its own request: Enter in a name field must not delete the photo.
func (p *plugin) deletePhoto(ctx *web.Context) error {
	return pimweb.Run(ctx, pimweb.Action[*carddav.Client]{Client: p.Client, List: "contacts.list", Done: pimweb.Quiet[*carddav.Client],
		Do: func(ctx *web.Context, ref pim.Ref[*carddav.Client]) error {
			return contacts.ChangeCard(ctx.Request().Context(), ref, func(card vcard.Card) { delete(card, vcard.FieldPhoto) })
		}})
}

func (p *plugin) color(ctx *web.Context) error {
	return pimweb.Star(ctx, p.Client, "contacts.list", "contacts.contact", func(ctx *web.Context, ref pim.Ref[*carddav.Client], name string) (was string, err error) {
		err = contacts.ChangeCard(ctx.Request().Context(), ref, func(card vcard.Card) {
			was = contacts.CardColor(card)
			contacts.SetColor(card, name)
		})
		return was, err
	})
}
