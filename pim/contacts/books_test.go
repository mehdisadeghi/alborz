package contacts

import "testing"

// A header's address finds the card that holds it, without case; an unknown one finds none.
func TestAnAddressFindsTheCardHoldingIt(t *testing.T) {
	cards := []Card{{Name: "Jochen Doe", Email: "Jochen@Doe.example", Path: "/books/a/1.vcf"}}
	got, ok := MatchCard(cards, "jochen@doe.example")
	if !ok {
		t.Fatal("the address did not find its card")
	}
	if got.Name != "Jochen Doe" || got.Path == "" {
		t.Errorf("matched %q at %q, want the card's name and path", got.Name, got.Path)
	}
	if _, ok := MatchCard(cards, "other@example.org"); ok {
		t.Error("an address no card holds matched one")
	}
}
