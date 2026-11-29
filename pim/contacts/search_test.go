package contacts

import (
	"testing"

	"git.mehdix.org/alborz/search"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav/carddav"
)

// A remembered part of a phone number finds the card by its digits alone, and a negated one
// keeps the card out; a key is never read as a number.
func TestAPhoneNumbersPartFindsTheCard(t *testing.T) {
	card := vcard.Card{}
	card.AddValue(vcard.FieldFormattedName, "Jürgen Weiß")
	card.AddValue(vcard.FieldTelephone, "+49 30 1234-567")
	card.AddValue(vcard.FieldTelephone, "(030) 987 654")
	ao := AddressObject{AddressObject: &carddav.AddressObject{Card: card}}
	for _, tc := range []struct {
		query string
		want  bool
	}{
		{"1234567", true}, {"987 654", true}, {"+49301234567", true}, {"567", true},
		{"98765", true}, {"-987654", false}, {"-1234567", false},
		{"tel:987654", false}, {"jürgen 987654", true}, {"jürgen 111", false},
		{"jürgen", true}, {"smith", false},
	} {
		if got := ao.Matches(search.Parse(tc.query)); got != tc.want {
			t.Errorf("%q: Matches %v, want %v", tc.query, got, tc.want)
		}
	}
}
