package contacts

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/pim"
	"git.mehdix.org/alborz/pim/dav"
	"git.mehdix.org/alborz/pim/store"
	"git.mehdix.org/alborz/search"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/carddav"
	"golang.org/x/image/draw"
)

var ErrNoAddressBook = alborz.NotFound("notfound.addressbook")

// The colour is InfCloud's, which the server keeps as a dead property.
var colorName = xml.Name{Space: "http://inf-it.com/ns/ab/", Local: "addressbook-color"}

type bookColor struct {
	XMLName xml.Name `xml:"http://inf-it.com/ns/ab/ addressbook-color"`
	Color   string   `xml:",chardata"`
}

func listAddressBooks(ctx context.Context, client *http.Client, baseURL *url.URL, homes []dav.Home) ([]dav.Collection, []error) {
	c, err := carddav.NewClient(client, baseURL.String())
	if err != nil {
		return nil, []error{err}
	}
	return dav.ListCollections(ctx, homes, func(ctx context.Context, home string) ([]dav.Collection, error) {
		books, err := c.FindAddressBooks(ctx, home, colorName)
		if err != nil {
			return nil, err
		}
		out := make([]dav.Collection, len(books))
		for i, b := range books {
			out[i] = dav.Collection{Path: b.Path, Name: b.Name, Writable: !b.ReadOnly}
			for _, d := range b.DeadProperties {
				var color bookColor
				if err := xml.Unmarshal(d.XML, &color); err != nil {
					return nil, err
				}
				out[i].Color = strings.TrimSpace(color.Color)
			}
		}
		return out, nil
	})
}

func colorProperty(color string) ([]webdav.DeadProperty, error) {
	if color == "" {
		return nil, nil
	}
	b, err := xml.Marshal(bookColor{Color: color})
	return []webdav.DeadProperty{{Name: colorName, XML: b}}, err
}

// Extended MKCOL (RFC 5689) sets the properties in the same round trip. A server that does not keep
// InfCloud's colour answers 400, so the book is made again without it: the name is what the reader asked
// for, the colour is theirs to set again on a server that keeps it.
func makeBook(ctx context.Context, client *http.Client, base *url.URL, path, name, color string, _ []string) error {
	c, err := carddav.NewClient(client, base.String())
	if err != nil {
		return err
	}
	dead, err := colorProperty(color)
	if err != nil {
		return err
	}
	if err := c.CreateAddressBook(ctx, &carddav.AddressBook{Path: path, Name: name, DeadProperties: dead}); err != nil {
		if code, ok := webdav.HTTPErrorCode(err); !ok || code != http.StatusBadRequest {
			return err
		}
		return c.CreateAddressBook(ctx, &carddav.AddressBook{Path: path, Name: name})
	}
	return nil
}

func changeBook(ctx context.Context, client *http.Client, base *url.URL, path string, name, color *string) error {
	c, err := carddav.NewClient(client, base.String())
	if err != nil {
		return err
	}
	var dead []webdav.DeadProperty
	if color != nil {
		if dead, err = colorProperty(*color); err != nil {
			return err
		}
	}
	if err := c.UpdateAddressBook(ctx, path, &carddav.AddressBookUpdate{Name: name, DeadProperties: dead}); err != nil {
		if color == nil {
			return err
		}
		if code, ok := webdav.HTTPErrorCode(err); !ok || code != http.StatusBadRequest {
			return err
		}
		// The colour is refused: the name is written on its own.
		return c.UpdateAddressBook(ctx, path, &carddav.AddressBookUpdate{Name: name})
	}
	return nil
}

func newClient(u *url.URL, httpClient *http.Client) (*carddav.Client, error) {
	return carddav.NewClient(httpClient, u.String())
}

type AddressObject struct {
	*carddav.AddressObject

	Account string
}

func (ao AddressObject) DisplayName() string {
	if fn := ao.Card.PreferredValue("FN"); fn != "" {
		return fn
	}
	if n := ao.Card.Name(); n != nil {
		parts := []string{n.GivenName, n.AdditionalName, n.FamilyName}
		var nonEmpty []string
		for _, p := range parts {
			if p != "" {
				nonEmpty = append(nonEmpty, p)
			}
		}
		if len(nonEmpty) > 0 {
			return strings.Join(nonEmpty, " ")
		}
	}
	for _, field := range []string{vcard.FieldNickname, vcard.FieldOrganization, vcard.FieldEmail, vcard.FieldTelephone} {
		if v := ao.Card.PreferredValue(field); v != "" {
			return v
		}
	}
	return ao.Path
}

func (ao AddressObject) PhotoURL() string {
	return ao.Card.PreferredValue("PHOTO")
}

// A group is a KIND:group card naming its MEMBERs (RFC 6350); Apple's 3.0 names are read too.
const (
	appleKindField   = "X-ADDRESSBOOKSERVER-KIND"
	appleMemberField = "X-ADDRESSBOOKSERVER-MEMBER"
	// UIDPrefix is the URN a card's UID and a group's members are written as.
	UIDPrefix = "urn:uuid:"
)

// IsGroup reports whether the card is a group of contacts.
func (ao AddressObject) IsGroup() bool {
	return ao.Card.Kind() == vcard.KindGroup || strings.EqualFold(ao.Card.Value(appleKindField), string(vcard.KindGroup))
}

// UID is the card's UID without the URN wrapper.
func (ao AddressObject) UID() string {
	return strings.TrimPrefix(ao.Card.Value(vcard.FieldUID), UIDPrefix)
}

// Members are the UIDs a group names, in the order the card lists them.
func (ao AddressObject) Members() []string {
	var out []string
	for _, member := range append(ao.Card.Members(), ao.Card.Values(appleMemberField)...) {
		if uid := strings.TrimPrefix(member, UIDPrefix); uid != "" {
			out = append(out, uid)
		}
	}
	return out
}

// Categories are the words the contact is filed under (RFC 6350 6.7.1).
func (ao AddressObject) Categories() []string {
	words := ao.Card.Categories()
	slices.Sort(words)
	return slices.Compact(words)
}

// SetMembers writes a group's membership, replacing what was there.
func SetMembers(card vcard.Card, uids []string) {
	delete(card, appleMemberField)
	members := make([]string, len(uids))
	for i, uid := range uids {
		members[i] = UIDPrefix + uid
	}
	card.SetMembers(members)
}

// The colour is on the card, so it travels with it (ADR 17).
const colorField = "X-ALBORZ-COLOR"

// Color is the contact's own colour, one of the seven, or empty.
func (ao AddressObject) Color() string {
	return CardColor(ao.Card)
}

// CardColor is the colour written on a card, one of the seven, or empty.
func CardColor(card vcard.Card) string {
	name := card.Value(colorField)
	if !alborz.IsFlagColor(name) {
		return ""
	}
	return name
}

// SetColor writes one of the seven on a card, or clears it.
func SetColor(card vcard.Card, name string) {
	if name == "" {
		delete(card, colorField)
		return
	}
	card.SetValue(colorField, name)
}

// Modified is when the card last changed; vCard has no property for its creation.
func (ao AddressObject) Modified() time.Time {
	return Modified(ao.AddressObject)
}

func WriteCard(ctx context.Context, c *carddav.Client, at string, card vcard.Card) error {
	card.SetRevision(time.Now())
	_, err := c.PutAddressObject(ctx, at, card, nil)
	return err
}

// GetObject is the card at p, or alborz.ErrUnreadable for an answer that does not parse.
func GetObject(ctx context.Context, c *carddav.Client, p string) (*carddav.AddressObject, error) {
	ao, err := c.GetAddressObject(ctx, p)
	if err = dav.ObjectError(ctx, p, err); err != nil {
		return nil, err
	}
	return ao, err
}

// Unparsed is the card of book the client could not parse.
func Unparsed(book string, ao *carddav.AddressObject) pim.Unread {
	_, err := vcard.NewDecoder(bytes.NewReader(ao.Raw)).Decode()
	return pim.Unread{Collection: book, Err: fmt.Errorf("%s: %w", ao.Path, err)}
}

func ChangeCard(ctx context.Context, ref pim.Ref[*carddav.Client], change func(vcard.Card)) error {
	_, err := pim.Reapplied(func() (*carddav.AddressObject, error) {
		ao, err := GetObject(ctx, ref.Client, ref.Path)
		if err != nil {
			return nil, fmt.Errorf("failed to read the contact: %w", err)
		}
		change(ao.Card)
		ao.Card.SetRevision(time.Now())
		return ref.Client.PutAddressObject(ctx, ao.Path, ao.Card, &carddav.PutAddressObjectOptions{IfMatch: dav.IfUnchanged(ao.ETag)})
	})
	return err
}

func Join(cards [][]byte) ([]byte, error) {
	var buf bytes.Buffer
	for _, card := range cards {
		buf.Write(card)
		if !bytes.HasSuffix(card, []byte("\n")) {
			buf.WriteString("\r\n")
		}
	}
	return buf.Bytes(), nil
}

// WarmAccount reads the login's address books, so the pages open from the mirror.
func (p *Books) WarmAccount(ctx context.Context, s *alborz.Login) error {
	c, books, err := p.Open(ctx, s)
	if err != nil {
		return err
	}
	query := Query()
	for _, r := range dav.Each(ctx, books, func(ctx context.Context, book dav.Collection) (int, error) {
		_, err := c.QueryAddressBook(ctx, book.Path, &query)
		return 0, err
	}) {
		if r.Err != nil {
			return r.Err
		}
	}
	return nil
}

// Books are every account's address books.
type Books struct {
	DAV *dav.Provider
	// remembering keeps two writers from making the account's Previous recipients twice.
	remembering sync.Mutex
	// dated holds, per account and address book, the contacts that name a date as the copy its stamp marks held them.
	datedMu sync.Mutex
	dated   map[string]datedBook
	// named holds, per account, the cards its books hold, so a mail list names its people
	// without asking CardDAV per row.
	namedMu sync.Mutex
	named   map[string]namedHold
}

// A card changed in another client shows itself once the hold passes; a card changed here drops it.
const namesHold = 30 * time.Second

type namedHold struct {
	at    time.Time
	cards []Card
}

// Client is the login's CardDAV client.
func (p *Books) Client(ctx context.Context, login *alborz.Login) (*carddav.Client, error) {
	return newClient(dav.Base(), p.DAV.HTTPClient(ctx, login))
}

func findHome(ctx context.Context, client *http.Client, endpoint string) (string, error) {
	c, err := carddav.NewClient(client, endpoint)
	if err != nil {
		return "", err
	}
	principal, err := c.FindCurrentUserPrincipal(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to query CardDAV principal: %w", err)
	}
	homeSet, err := c.FindAddressBookHomeSet(ctx, principal)
	if err != nil {
		return "", fmt.Errorf("failed to query CardDAV address book home set: %w", err)
	}
	return homeSet, nil
}

// Open is the login's client with its address books.
func (p *Books) Open(ctx context.Context, login *alborz.Login) (*carddav.Client, []dav.Collection, error) {
	c, infos, err := dav.Opened(ctx, p.DAV, login, p.Client)
	if err != nil {
		return nil, nil, err
	}
	if len(infos) == 0 {
		return nil, nil, ErrNoAddressBook
	}
	return c, infos, nil
}

// New finds each served domain's CardDAV server.
func New(srv *alborz.Server, st *store.Store) (*Books, error) {
	provider, err := dav.NewProvider(srv, st, dav.Kind{
		Name: "carddav", Label: "CardDAV",
		Schemes: [2]string{"carddavs", "carddav+insecure"},
		// Address books change rarely.
		Poll:     10 * time.Minute,
		Discover: carddav.DiscoverContextURL,
		Own:      func(s dav.Services) string { return s.CardDAV },
		Holds:    store.AddressBook,
		FindHome: findHome,
		List:     listAddressBooks,
		Make:     makeBook,
		Change:   changeBook,
		Unnamed:  "contacts",
	})
	if err != nil {
		return nil, err
	}
	b := &Books{DAV: provider, dated: map[string]datedBook{}, named: map[string]namedHold{}}
	srv.OnAccountGone = append(srv.OnAccountGone, func(username string) { b.keepDates(username, nil); b.ForgetNames(username) })
	return b, nil
}

// Small on purpose: the card carries the picture inline, fetched on every visit.
const photoLongestSide = 320

var ErrPhotoUnreadable = errors.New("carddav: photo is not an image")

// Past this the bytes grow faster than a thumbnail improves.
const photoQuality = 82

// SetPhoto puts the picture into the card, made small.
func SetPhoto(card vcard.Card, r io.Reader) error {
	src, _, err := image.Decode(r)
	if err != nil {
		return ErrPhotoUnreadable
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > photoLongestSide || h > photoLongestSide {
		if w >= h {
			h = h * photoLongestSide / w
			w = photoLongestSide
		} else {
			w = w * photoLongestSide / h
			h = photoLongestSide
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: photoQuality}); err != nil {
		return ErrPhotoUnreadable
	}
	// vCard 4.0 carries the picture as a data URI, 3.0 as an encoded property.
	encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
	if card.Value(vcard.FieldVersion) == "3.0" {
		card.Set(vcard.FieldPhoto, &vcard.Field{
			Value:  encoded,
			Params: vcard.Params{"ENCODING": {"b"}, "TYPE": {"JPEG"}},
		})
		return nil
	}
	card.Set(vcard.FieldPhoto, &vcard.Field{Value: "data:image/jpeg;base64," + encoded})
	return nil
}

func Modified(ao *carddav.AddressObject) time.Time {
	if rev, err := ao.Card.Revision(); err == nil && !rev.IsZero() {
		return rev
	}
	return ao.ModTime
}

// A birthday with no year (--0412) is shown as written. A date counted in a calendar of its own is
// shown on the Gregorian day it lands on, so the day a page names is the day the date comes to.
func Birthday(card vcard.Card) string {
	if d, ok := BirthdayDate(card); ok {
		if t := d.LandsOn(); !t.IsZero() {
			return t.Format("2006-01-02")
		}
	}
	if day, err := card.Birthday(); err == nil && !day.IsZero() {
		return day.Format("2006-01-02")
	}
	return card.Value(vcard.FieldBirthday)
}

// Matched by position, so a TYPE or PREF synced onto a field survives an edit that left it alone.
func WithValues(fields []*vcard.Field, values []string) []*vcard.Field {
	var out []*vcard.Field
	for _, value := range values {
		if value = strings.TrimSpace(value); value == "" {
			continue
		}
		if len(out) < len(fields) {
			field := fields[len(out)]
			field.Value = value
			out = append(out, field)
		} else {
			out = append(out, &vcard.Field{Value: value})
		}
	}
	return out
}

// Query asks for every card whole: the list reads the colour, categories, revision and members, and
// a search is matched here (Matches), not by the server.
func Query() carddav.AddressBookQuery {
	return carddav.AddressBookQuery{DataRequest: carddav.AddressDataRequest{AllProp: true}}
}

var searched = []string{vcard.FieldFormattedName, vcard.FieldName, vcard.FieldNickname, vcard.FieldOrganization, vcard.FieldEmail}

// digitsOf keeps a value's digits alone, so a remembered part of a phone number names its card
// whatever spaces, dashes and brackets the card's number is written with.
func digitsOf(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			b = append(b, s[i])
		}
	}
	return string(b)
}

// hasDigit says a term carries a digit, so it can be read as a part of a phone number.
func hasDigit(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r >= '0' && r <= '9' })
}

// Matches says whether a query finds the card in its names, organisation or addresses; a term
// with a digit in it and no key finds the card by any of its phone numbers' digits too, so a
// number's remembered part is enough. A key is read as its text, as mail reads a key it does not know.
func (ao AddressObject) Matches(q search.Query) bool {
	var fields []string
	for _, name := range searched {
		fields = append(fields, ao.Card.Values(name)...)
	}
	text := search.Fold(strings.Join(fields, "\n"))
	var phones []string
	for _, tel := range ao.Card.Values(vcard.FieldTelephone) {
		if d := digitsOf(tel); d != "" {
			phones = append(phones, d)
		}
	}
	for _, term := range q {
		needle := term.Value
		if term.Key != "" {
			needle = term.Key + ":" + term.Value
		}
		found := strings.Contains(text, search.Fold(needle))
		if !found && term.Key == "" && hasDigit(term.Value) {
			wanted := digitsOf(term.Value)
			found = wanted != "" && slices.ContainsFunc(phones, func(p string) bool { return strings.Contains(p, wanted) })
		}
		if found == term.Not {
			return false
		}
	}
	return true
}
