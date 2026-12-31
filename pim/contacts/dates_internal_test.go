package contacts

import "testing"

func TestHeldDatedReturnsWhatWasRead(t *testing.T) {
	p := &Books{dated: map[string]datedBook{
		datedKey("a@example.org", "/books/main"): {stamp: "1", contacts: []Dated{{Name: "Ada"}}},
	}}
	got, ok := p.heldDated(datedKey("a@example.org", "/books/main"))
	if !ok || len(got) != 1 || got[0].Name != "Ada" {
		t.Fatalf("heldDated = %v, %v; want the read copy", got, ok)
	}
	if _, ok := p.heldDated(datedKey("a@example.org", "/books/other")); ok {
		t.Fatal("heldDated found a book never read")
	}
}
