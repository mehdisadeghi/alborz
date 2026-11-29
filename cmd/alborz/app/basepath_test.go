package app_test

import (
	"net/http"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// A public URL with a path serves every page below it, and names the base from the host's root.
func TestAPublicURLBaseServesPagesBelowIt(t *testing.T) {
	a := Alborz(t, PublicURL("https://example.test/app"))
	if got, want := a.Path("auth.login"), "/app/login"; got != want {
		t.Errorf("login path = %q, want %q", got, want)
	}
	if got, want := a.Path("mail.home"), "/app/"; got != want {
		t.Errorf("mail home = %q, want %q", got, want)
	}
	// DAV keeps its fixed address at the host root (ADR 111).
	if got, want := a.Path("dav.collections"), "/alborz/dav/"; got != want {
		t.Errorf("DAV address = %q, want %q", got, want)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, a.URL+path, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	if resp := get("/"); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/app/" {
		t.Errorf("GET / answered %d %q, want 302 to /app/", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := get("/app/login"); resp.StatusCode != http.StatusOK {
		t.Errorf("GET /app/login answered %d", resp.StatusCode)
	}
	// An unknown path under the base is a page miss, not a method miss.
	c := a.SignIn(t, User)
	req, _ := http.NewRequest(http.MethodGet, a.URL+"/app/nope", nil)
	if resp := c.Do(t, req); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a signed-in GET /app/nope answered %d, want 404", resp.StatusCode)
	}
}
