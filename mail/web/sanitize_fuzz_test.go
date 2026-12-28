package web

import (
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// FuzzIncomingHTMLSanitizer checks that hostile mail HTML cannot keep scripts,
// event handlers or active CSS after sanitization.
func FuzzIncomingHTMLSanitizer(f *testing.F) {
	for _, seed := range []string{
		`<p>hello</p>`,
		`<script>alert(1)</script><p>safe</p>`,
		`<img src="https://example.org/a.png" onerror="alert(1)">`,
		`<div style="background-image:url(javascript:alert(1))">x</div>`,
		`<a href="javascript:alert(1)">link</a>`,
		`<style>p{background:url(https://tracker.invalid/x)}</style><p>x</p>`,
		`<svg onload="alert(1)"><math><mtext>x</mtext></math></svg>`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		san := sanitizer{raw: "/raw", proxy: "/proxy", allowRemoteResources: false}
		out, err := san.sanitizeHTML([]byte(raw))
		if err != nil {
			return
		}
		if !utf8.Valid(out) {
			t.Fatalf("sanitized output is not valid UTF-8")
		}
		doc, err := html.Parse(strings.NewReader(string(out)))
		if err != nil {
			t.Fatalf("sanitized output does not parse: %v", err)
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
					switch key {
					case "href", "src", "cite", "background":
						v := strings.ToLower(strings.TrimSpace(a.Val))
						if strings.HasPrefix(v, "javascript:") || strings.HasPrefix(v, "data:") {
							t.Fatalf("dangerous %s survived: %s", key, out)
						}
					}
					if strings.EqualFold(n.Data, "style") {
						for c := n.FirstChild; c != nil; c = c.NextSibling {
							if c.Type == html.TextNode {
								v := strings.ToLower(c.Data)
								if strings.Contains(v, "javascript:") || strings.Contains(v, "url(http") {
									t.Fatalf("active style survived: %s", out)
								}
							}
						}
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
	})
}
