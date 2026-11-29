package alborz

import "testing"

// A public URL may name a path below the host, but only a clean one.
func TestParsePublicURL(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
	}{
		{"https://example.org", "https://example.org"},
		{"https://example.org/", "https://example.org"},
		{"http://localhost:8080", "http://localhost:8080"},
		{"https://example.org/app", "https://example.org/app"},
		{"https://example.org/app/", "https://example.org/app"},
		{"https://example.org/a/b", "https://example.org/a/b"},
	} {
		u, err := ParsePublicURL(tc.raw)
		if err != nil {
			t.Errorf("%q: %v", tc.raw, err)
			continue
		}
		if got := u.String(); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.raw, got, tc.want)
		}
	}
	for _, raw := range []string{
		"example.org",
		"ftp://example.org",
		"https://",
		"https://example.org/app?x=1",
		"https://example.org/app#fragment",
		"https://example.org//app",
		"https://example.org/app/../b",
		"https://example.org/./app",
		"https://example.org/a b",
		"https://example.org/a%2Fb",
	} {
		if u, err := ParsePublicURL(raw); err == nil {
			t.Errorf("%q accepted as %q", raw, u)
		}
	}
}

// Setup keeps the path it now accepts, not just the origin.
func TestSetupPublicURLKeepsThePath(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://example.org/app", "https://example.org/app"},
		{"https://example.org/app/", "https://example.org/app"},
		{"https://example.org", "https://example.org"},
	} {
		got, err := setupPublicURL(tc.raw)
		if err != nil {
			t.Errorf("%q: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.raw, got, tc.want)
		}
	}
}
