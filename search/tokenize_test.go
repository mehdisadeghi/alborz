package search

import "testing"

func TestTokenizeFoldsCaseAndScriptVariants(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"Grüße aus der Hauptstraße", []string{"grüsse", "aus", "der", "hauptstrasse"}},
		{"Jürgen Weiß <j@example.org>", []string{"jürgen", "weiss", "j", "example", "org"}},
		// Arabic yeh/kaf and Persian yeh/kaf fold to the same tokens.
		{"مريم", []string{"مریم"}},
		{"كتاب", []string{"کتاب"}},
		// The Persian half-space separates words.
		{"می\u200cشود", []string{"می", "شود"}},
		{"2026-03-14", []string{"2026", "03", "14"}},
		{"", nil},
	}
	for _, tc := range tests {
		got := Tokenize(tc.in)
		if len(got) != len(tc.want) {
			t.Errorf("Tokenize(%q) = %q, want %q", tc.in, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("Tokenize(%q) = %q, want %q", tc.in, got, tc.want)
				break
			}
		}
	}
}
