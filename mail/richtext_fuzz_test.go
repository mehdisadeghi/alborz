package mail

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// FuzzComposedHTML checks the rich-text sanitizer and direction rewriting over
// arbitrary pasted HTML: no panic, valid UTF-8, no active elements survive.
// Assertions run on the parsed tree, not substrings, so hostile words in
// legitimate text nodes do not read as escapes.
func FuzzComposedHTML(f *testing.F) {
	for _, seed := range []string{
		`<p>hello</p>`,
		`<p dir="rtl">سلام</p>`,
		`<p><a href="javascript:alert(1)">x</a></p>`,
		`<img src="/upload/1" onerror="x">`,
		`<ul><li>one</li></ul><blockquote cite="x"><p>q</p></blockquote>`,
		`<script>alert(1)</script>`,
		`<p>onerror= javascript:</p>`,
	} {
		f.Add(seed)
	}
	images := regexp.MustCompile(`^/upload/[A-Za-z0-9_-]+$`)
	f.Fuzz(func(t *testing.T, raw string) {
		policy := ComposedPolicy(images)
		out := ComposedHTML(policy, raw)
		if !utf8.ValidString(out) {
			t.Fatalf("output is not valid UTF-8")
		}
		doc, err := html.Parse(strings.NewReader(out))
		if err != nil {
			t.Fatalf("output does not parse: %v", err)
		}
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.ElementNode {
				if strings.EqualFold(n.Data, "script") {
					t.Fatalf("script element survived: %s", out)
				}
				for _, a := range n.Attr {
					key := strings.ToLower(a.Key)
					if strings.HasPrefix(key, "on") {
						t.Fatalf("event attribute %q survived: %s", a.Key, out)
					}
					if key == "href" || key == "src" {
						v := strings.ToLower(strings.TrimSpace(a.Val))
						if strings.HasPrefix(v, "javascript:") || strings.HasPrefix(v, "data:") {
							t.Fatalf("dangerous %s survived: %s", key, out)
						}
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
		_ = WithSignatureHTML(out, raw)
		_ = ComposedText(out)
	})
}
