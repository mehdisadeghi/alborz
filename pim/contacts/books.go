package contacts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	netmail "net/mail"
	"path"
	"slices"
	"strings"
	"time"
	"uuid"

	"git.mehdix.org/alborz/mail"
	"git.mehdix.org/alborz/pim"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/pim/dav"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav/carddav"
)

// Import reads the whole file before writing, so a refusal can say how much of it was saved.
func Import(ctx context.Context, client *carddav.Client, bookPath string, raw []byte) (int, error) {
	dec := vcard.NewDecoder(bytes.NewReader(raw))
	var cards []vcard.Card
	for {
		card, err := dec.Decode()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, &pim.UnreadableError{Err: err}
		}
		cards = append(cards, card)
	}
	put := func(uid string, card vcard.Card) error {
		// What go-vcard will not write is the file's fault, not the server's.
		if err := vcard.NewEncoder(io.Discard).Encode(card); err != nil {
			return &pim.UnreadableError{Err: err}
		}
		_, err := client.PutAddressObject(ctx, path.Join(bookPath, dav.SafeObjectName(uid)+".vcf"), card, nil)
		if err == nil {
			return nil
		}
		existing := cardPathByUID(ctx, client, bookPath, uid)
		if existing == "" {
			return err
		}
		_, err = client.PutAddressObject(ctx, existing, card, nil)
		return err
	}
	n := 0
	var refused []error
	for _, card := range cards {
		if _, ok := card[vcard.FieldVersion]; !ok {
			card.SetValue(vcard.FieldVersion, "4.0")
		}
		uid := card.Value(vcard.FieldUID)
		if uid == "" {
			uid = UIDPrefix + uuid.New().String()
			card.SetValue(vcard.FieldUID, uid)
		}
		err := put(uid, card)
		if pim.ObjectRefused(err) {
			refused = append(refused, fmt.Errorf("%s: %w", uid, err))
			continue
		} else if err != nil {
			return n, &pim.PartlySavedError{Saved: n, Total: len(cards), Err: fmt.Errorf("failed to write %s: %w", uid, err)}
		}
		n++
	}
	return pim.Saved(n, len(cards), refused)
}

func cardPathByUID(ctx context.Context, client *carddav.Client, bookPath, uid string) string {
	objects, err := client.QueryAddressBook(ctx, bookPath, &carddav.AddressBookQuery{
		DataRequest: carddav.AddressDataRequest{Props: []string{vcard.FieldUID}},
		PropFilters: []carddav.PropFilter{{Name: vcard.FieldUID, TextMatches: []carddav.TextMatch{{Text: uid, MatchType: carddav.MatchEquals, Collation: carddav.CollationOctet}}}},
	})
	if err != nil || len(objects) == 0 {
		return ""
	}
	return objects[0].Path
}

func Export(ctx context.Context, client *carddav.Client, bookPath string) ([]byte, error) {
	objects, err := client.QueryAddressBook(ctx, bookPath, &carddav.AddressBookQuery{
		DataRequest: carddav.AddressDataRequest{AllProp: true},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read the address book: %v", err)
	}
	var buf bytes.Buffer
	enc := vcard.NewEncoder(&buf)
	var left []error
	for _, obj := range objects {
		if obj.Card == nil {
			left = append(left, Unparsed("", &obj).Err)
			continue
		}
		if err := enc.Encode(obj.Card); err != nil {
			return nil, fmt.Errorf("failed to write a card: %v", err)
		}
	}
	if len(left) > 0 {
		return buf.Bytes(), &pim.LeftOutError{Left: len(left), Err: errors.Join(left...)}
	}
	return buf.Bytes(), nil
}

// Distinct are the addresses each once, a named form kept over a bare one.
func Distinct(addrs []*netmail.Address) []*netmail.Address {
	var out []*netmail.Address
	at := make(map[string]int)
	for _, a := range addrs {
		// A group's start and end carry no address.
		if !strings.ContainsRune(a.Address, '@') {
			continue
		}
		key := strings.ToLower(a.Address)
		if i, ok := at[key]; ok {
			if out[i].Name == "" {
				out[i].Name = a.Name
			}
			continue
		}
		at[key] = len(out)
		out = append(out, &netmail.Address{Name: a.Name, Address: a.Address})
	}
	return out
}

// Emails are the addresses the books hold, each with its card's name; a book that did not answer is in the error.
func Emails(ctx context.Context, c *carddav.Client, books []dav.Collection) ([]*netmail.Address, error) {
	query := carddav.AddressBookQuery{
		DataRequest: carddav.AddressDataRequest{Props: []string{vcard.FieldFormattedName, vcard.FieldEmail}},
		PropFilters: []carddav.PropFilter{{Name: vcard.FieldEmail}},
	}
	// One query per book, run together so the caller waits one round trip.
	results := dav.Each(ctx, books, func(ctx context.Context, book dav.Collection) ([]carddav.AddressObject, error) {
		return c.QueryAddressBook(ctx, book.Path, &query)
	})
	var out []*netmail.Address
	var errs []error
	for _, result := range results {
		errs = append(errs, result.Err)
		for _, ao := range result.Value {
			name := ao.Card.Value(vcard.FieldFormattedName)
			for _, email := range ao.Card.Values(vcard.FieldEmail) {
				if email != "" {
					out = append(out, &netmail.Address{Name: name, Address: email})
				}
			}
		}
	}
	return out, errors.Join(errs...)
}

// Card is one address a contact's card holds: the name to show and where the card lives.
type Card struct {
	Name, Email   string
	Path, Account string
}

// Cards are the cards the login's own address books hold. The Previous recipients book is left
// out: it holds addresses mail was written to, not contacts. A login without a book has none.
func (p *Books) Cards(ctx context.Context, s *alborz.Login) ([]Card, error) {
	c, books, err := p.Open(ctx, s)
	if errors.Is(err, ErrNoAddressBook) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	was, err := loadPrevious(ctx, s)
	if err != nil {
		return nil, err
	}
	own := slices.DeleteFunc(slices.Clone(books), func(b dav.Collection) bool { return b.Path == was.Book })
	query := carddav.AddressBookQuery{
		DataRequest: carddav.AddressDataRequest{Props: []string{vcard.FieldFormattedName, vcard.FieldEmail}},
		PropFilters: []carddav.PropFilter{{Name: vcard.FieldEmail}},
	}
	results := dav.Each(ctx, own, func(ctx context.Context, book dav.Collection) ([]carddav.AddressObject, error) {
		return c.QueryAddressBook(ctx, book.Path, &query)
	})
	var out []Card
	var errs []error
	for _, result := range results {
		errs = append(errs, result.Err)
		for _, ao := range result.Value {
			for _, email := range ao.Card.Values(vcard.FieldEmail) {
				if email == "" {
					continue
				}
				out = append(out, Card{
					Name:    ao.Card.PreferredValue(vcard.FieldFormattedName),
					Email:   email,
					Path:    ao.Path,
					Account: result.Site.Account,
				})
			}
		}
	}
	return out, errors.Join(errs...)
}

// Named is the login's cards, kept for a moment so one page of mail asks once rather than per row.
func (p *Books) Named(ctx context.Context, s *alborz.Login) ([]Card, error) {
	p.namedMu.Lock()
	if held, ok := p.named[s.Username()]; ok && time.Since(held.at) < namesHold {
		cards := held.cards
		p.namedMu.Unlock()
		return cards, nil
	}
	p.namedMu.Unlock()
	cards, err := p.Cards(ctx, s)
	if err != nil {
		return nil, err
	}
	p.namedMu.Lock()
	defer p.namedMu.Unlock()
	if len(cards) == 0 {
		delete(p.named, s.Username())
		return nil, nil
	}
	return cards, p.rememberNamed(s.Username(), cards)
}

func (p *Books) rememberNamed(user string, cards []Card) error {
	if p.named == nil {
		p.named = map[string]namedHold{}
	}
	p.named[user] = namedHold{at: time.Now(), cards: cards}
	return nil
}

// ForgetNames drops what one account's cards were held as, so a write shows on the next read.
func (p *Books) ForgetNames(user string) {
	p.namedMu.Lock()
	defer p.namedMu.Unlock()
	delete(p.named, user)
}

// MatchCard is the card holding an address, compared without case.
func MatchCard(cards []Card, addr string) (Card, bool) {
	for _, c := range cards {
		if strings.EqualFold(c.Email, addr) {
			return c, true
		}
	}
	return Card{}, false
}

// Addresses are the addresses the login's address books hold, and apart those only Previous
// recipients holds; none where it has no book.
func (p *Books) Addresses(ctx context.Context, s *alborz.Login) (contacts, recipients []string, err error) {
	c, books, err := p.Open(ctx, s)
	if errors.Is(err, ErrNoAddressBook) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	was, err := loadPrevious(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	own := slices.DeleteFunc(slices.Clone(books), func(b dav.Collection) bool { return b.Path == was.Book })
	addresses := func(books []dav.Collection) ([]string, error) {
		held, err := Emails(ctx, c, books)
		out := make([]string, len(held))
		for i, a := range held {
			out[i] = a.Address
		}
		return out, err
	}
	if contacts, err = addresses(own); err != nil {
		return nil, nil, err
	}
	if prev := dav.At(books, was.Book); prev != nil {
		recipients, err = addresses([]dav.Collection{*prev})
	}
	return contacts, recipients, err
}

// AddCard writes a new card for one address into book.
func AddCard(ctx context.Context, c *carddav.Client, book string, addr *netmail.Address) (*carddav.AddressObject, error) {
	id := uuid.New().String()
	name := addr.Name
	if name == "" {
		name = addr.Address
	}
	card := vcard.Card{}
	card.SetValue(vcard.FieldVersion, "4.0")
	card.SetValue(vcard.FieldUID, UIDPrefix+id)
	card.SetValue(vcard.FieldFormattedName, name)
	card.SetValue(vcard.FieldEmail, addr.Address)
	at, _, ifNoneMatch := pim.Target(book, id+".vcf", "", "")
	ao, err := c.PutAddressObject(ctx, at, card, &carddav.PutAddressObjectOptions{IfNoneMatch: ifNoneMatch})
	if err != nil {
		return nil, err
	}
	ao.Card = card
	return ao, nil
}

// previousKey keeps, per account, what became of its Previous recipients.
const previousKey = "carddav.previous"

type previous struct {
	// Book is the one made for them, empty until the first address; one the reader deleted is not made again.
	Book string
	// Seeded is Sent read for them once.
	Seeded bool
}

func loadPrevious(ctx context.Context, s *alborz.Login) (previous, error) {
	var was previous
	if err := s.Store().Get(ctx, previousKey, &was); err != nil && err != alborz.ErrNoStoreEntry {
		return was, err
	}
	return was, nil
}

// Recent is the point: an old recipient is not who the writer reaches for.
const seedDepth = 200

// Seed fills the book called name with the recipients of the login's recent sent mail, once.
func (p *Books) Seed(ctx context.Context, s *alborz.Login, name string) error {
	was, err := loadPrevious(ctx, s)
	if err == nil && was.Seeded {
		return nil
	}
	var addrs []*netmail.Address
	if err == nil {
		addrs, err = mail.SentRecipients(s, seedDepth)
	}
	if err == nil {
		err = p.Remember(ctx, s, name, addrs, true)
	}
	return err
}

// Remember adds to Previous recipients the addresses no address book of the account holds.
func (p *Books) Remember(ctx context.Context, s *alborz.Login, name string, addrs []*netmail.Address, seeding bool) error {
	p.remembering.Lock()
	defer p.remembering.Unlock()
	was, err := loadPrevious(ctx, s)
	if err != nil {
		return err
	}
	if seeding && was.Seeded {
		return nil
	}
	now := was
	now.Seeded = was.Seeded || seeding
	c, err := p.Client(ctx, s)
	if err != nil {
		return err
	}
	books, err := p.DAV.Collections(ctx, s)
	if err != nil {
		return err
	}
	if now.Book == "" || dav.At(books, now.Book) != nil {
		held, err := Emails(ctx, c, books)
		if err != nil {
			return err
		}
		known := make(map[string]bool)
		for _, a := range held {
			known[strings.ToLower(a.Address)] = true
		}
		var fresh []*netmail.Address
		for _, a := range Distinct(addrs) {
			if !known[strings.ToLower(a.Address)] {
				fresh = append(fresh, a)
			}
		}
		if len(fresh) > 0 && now.Book == "" {
			if now.Book, err = p.DAV.Create(ctx, s, name, dav.DefaultColor, dav.SourceHere, nil); err != nil {
				return err
			}
			if err := s.Store().Put(ctx, previousKey, &now); err != nil {
				return err
			}
		}
		for _, a := range fresh {
			if _, err := AddCard(ctx, c, now.Book, a); err != nil {
				return err
			}
		}
	}
	if now == was {
		return nil
	}
	return s.Store().Put(ctx, previousKey, &now)
}

// IsPrevious reports whether c is the account's Previous recipients book, the
// one Remember made and the store still names. An error leaves the caller
// unable to tell, so it must fail closed rather than assume "not previous".
func (p *Books) IsPrevious(ctx context.Context, s *alborz.Login, c dav.Collection) (bool, error) {
	was, err := loadPrevious(ctx, s)
	if err != nil {
		return false, err
	}
	return was.Book != "" && c.Path == was.Book, nil
}
