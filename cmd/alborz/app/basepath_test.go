package app_test

import (
	"net/http"
	"net/url"
	"strings"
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

	// The shell reads the page's path below the base: the rail draws, its swap and the
	// person menu's account switch stay within /app (ADR 111).
	home := c.Page(t, "mail.home")
	for _, missing := range []string{
		`<aside id="page-rail"`,
		`hx-boost="false" hx-target="#main"`,
		`data-go="m" data-tour="sections" class="active" aria-current="page"`,
	} {
		if !strings.Contains(home, missing) {
			t.Errorf("the mailbox page below the base draws no %s", missing)
		}
	}
	if !strings.Contains(home, `href="/app/mailbox/INBOX?account=`) {
		t.Errorf("the person menu's account switch leaves the base")
	}
	cal := c.Page(t, "calendar.month")
	if !strings.Contains(cal, `href="/app/calendar?account=`) {
		t.Errorf("the person menu's section switch leaves the base")
	}
	sb := c.Page(t, "mail.sidebar", url.Values{"path": {a.Path("mail.mailbox", "INBOX")}})
	if !strings.Contains(sb, `hx-boost="false" hx-target="#main"`) || !strings.Contains(sb, "hx-get=") {
		t.Errorf("the sidebar swap below the base degrades to a page load")
	}
}

// A proxy that strips a path alborz does not serve is refused where it is told of, not half-served.
func TestAProxyPrefixMustMatchTheBase(t *testing.T) {
	ask := func(a *App, prefix string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, a.URL+"/app/login", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-Prefix", prefix)
		resp := a.Client().Do(t, req)
		return resp.StatusCode, resp.Text
	}
	a := Alborz(t, PublicURL("https://example.test/app"), TrustedProxies("127.0.0.1"))
	if code, _ := ask(a, "/app"); code != http.StatusOK {
		t.Errorf("a proxy forwarding the base answered %d", code)
	}
	if code, text := ask(a, "/elsewhere"); code != http.StatusBadRequest || !strings.Contains(text, "-public-url") {
		t.Errorf("a proxy stripping another path answered %d %q, want 400 naming the fix", code, text)
	}
	// The same header from a peer that is no proxy is nobody's business.
	plain := Alborz(t, PublicURL("https://example.test/app"))
	if code, _ := ask(plain, "/elsewhere"); code != http.StatusOK {
		t.Errorf("an untrusted header was believed: %d", code)
	}
}
