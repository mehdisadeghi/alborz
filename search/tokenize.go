package search

import (
	"strings"
	"unicode"
)

// Tokenize splits text into folded search tokens for the index. Letters,
// numbers and combining marks form tokens; punctuation, whitespace and
// formatting characters such as the Persian zero-width non-joiner separate them.
// A token is Folded so every comparison ignores case and Arabic/Persian
// letter variants (ADR 21, ADR 113).
func Tokenize(s string) []string {
	folded := Fold(s)
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, r := range folded {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}
