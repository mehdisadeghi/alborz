package web_test

import (
	"crypto/tls"
	"crypto/x509"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
	"git.mehdix.org/alborz/internal/config"
	"github.com/BurntSushi/toml"
)

// setupTrust re-runs the test alone, keeping the fixture CA out of the other HTTP tests' process-wide
// trust store; it returns the CA's server config in that run, and nil in the caller, which then returns.
func setupTrust(t *testing.T) *tls.Config {
	t.Helper()
	if os.Getenv("ALBORZ_SETUP_HTTP_TRUST_HELPER") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), "ALBORZ_SETUP_HTTP_TRUST_HELPER=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("HTTP setup handoff: %v\n%s", err, out)
		}
		return nil
	}
	certificate := httptest.NewTLSServer(http.NotFoundHandler())
	pool := x509.NewCertPool()
	pool.AddCert(certificate.Certificate())
	secure := certificate.TLS.Clone()
	secure.NextProtos = nil
	certificate.Close()
	t.Setenv("GODEBUG", "x509usefallbackroots=1")
	x509.SetFallbackRoots(pool)
	return secure
}

func TestSetupSavesTheBrowserOriginAndTheLocalProxy(t *testing.T) {
	secure := setupTrust(t)
	if secure == nil {
		return
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	fs := flag.NewFlagSet("alborz", flag.ContinueOnError)
	fs.String("config", path, "")
	cfg, err := config.Load(fs, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	a := Alborz(t, Unconfigured(), SaveSetup(cfg.SaveSetup))
	form := setupTLSForm(t, secure)
	form.Set("setup-code", a.Server.SetupCode())
	form.Set("trust-proxy", "1")
	req, err := http.NewRequest(http.MethodPost, a.URL+a.Path("auth.setup"), strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", a.URL)
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	c := a.Client()
	if resp := c.Do(t, req); resp.StatusCode != http.StatusFound {
		t.Fatalf("setup answered %s: %s", resp.Status, NoticeBar(resp.Text))
	}
	if page := c.Get(t, "auth.login"); !Says(t, page.Text, "setup.restartsite") {
		t.Fatalf("sign-in does not ask for a restart: %s", NoticeBar(page.Text))
	}
	var saved struct {
		PublicURL    string `toml:"public-url"`
		TrustedProxy string `toml:"trusted-proxy"`
	}
	if _, err := toml.DecodeFile(path, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.PublicURL != a.URL || saved.TrustedProxy != "127.0.0.1, ::1" {
		t.Fatalf("saved public-url %q and trusted-proxy %q, want %q and the loopback addresses", saved.PublicURL, saved.TrustedProxy, a.URL)
	}
}

func TestSetupRedirectsToLogin(t *testing.T) {
	secure := setupTrust(t)
	if secure == nil {
		return
	}
	for _, partial := range []bool{false, true} {
		form := setupTLSForm(t, secure)
		a := Alborz(t, Unconfigured())
		c := a.Client()
		form.Set("setup-code", a.Server.SetupCode())
		actions := []string{"finish"}
		if partial {
			actions = []string{"add", "discover", "finish"}
		}
		for _, action := range actions {
			posted := url.Values{"action": {action}, "setup-code": {a.Server.SetupCode()}}
			if action == "discover" {
				posted.Set("username", form.Get("username"))
			} else {
				if partial && action == "finish" {
					// The second domain sits on another server, so setup keeps domain mode.
					imap2, smtp2 := setupTLSProxy(t, secure, IMAP(t).Addr), setupTLSProxy(t, secure, SMTP(t).Addr)
					form.Set("imap-host", hostOnly(imap2))
					form.Set("imap-port", portOnly(imap2))
					form.Set("smtp-host", hostOnly(smtp2))
					form.Set("smtp-port", portOnly(smtp2))
				}
				form.Set("action", action)
				posted = form
			}
			req, err := http.NewRequest(http.MethodPost, a.URL+a.Path("auth.setup"), strings.NewReader(posted.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			status, redirect := http.StatusFound, "Location"
			if partial {
				req.Header.Set("HX-Request", "true")
				req.Header.Set("HX-Boosted", "true")
				status, redirect = http.StatusOK, "HX-Redirect"
			}
			resp := c.Do(t, req)
			switch action {
			case "add":
				if resp.StatusCode != http.StatusOK || len(a.Server.Domains()) != 0 {
					t.Fatalf("adding another domain did not keep the first domain pending: %s", resp.Status)
				}
				// The next-address step offers discovery alone, without the site fields.
				if strings.Count(resp.Text, `name="action"`) != 1 || !strings.Contains(resp.Text, `value="discover"`) {
					t.Fatalf("the next-address step does not offer discovery alone: %s", resp.Text)
				}
				for _, hidden := range []string{`name="public-url"`, `name="public-url-prefill"`, `name="trust-proxy"`, `name="trusted-proxy"`} {
					if strings.Contains(resp.Text, hidden) {
						t.Fatalf("the next-address step exposes the site field %s", hidden)
					}
				}
				// Discovery returns to the review step, with both actions and the site fields.
				resp = c.Post(t, "auth.setup", url.Values{"action": {"discover"}, "setup-code": {a.Server.SetupCode()}, "username": {User2}})
				if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusUnprocessableEntity {
					t.Fatalf("discovery after adding another domain answered %s", resp.Status)
				}
				if !strings.Contains(resp.Text, `name="public-url"`) || !strings.Contains(resp.Text, `value="finish"`) || !strings.Contains(resp.Text, `value="add"`) {
					t.Fatalf("discovery did not return to the review step: %s", resp.Text)
				}
				a.Client().Get(t, "auth.setup")
				if len(a.Server.SetupDomains(a.Server.SetupCode())) != 1 {
					t.Fatal("another browser cleared the owner's draft")
				}
				if page := c.Get(t, "auth.setup"); page.StatusCode != http.StatusOK || len(a.Server.SetupDomains(a.Server.SetupCode())) != 0 {
					t.Fatal("refresh did not clear the entire setup draft")
				}
				if resp := c.Post(t, "auth.setup", form); resp.StatusCode != http.StatusOK {
					t.Fatalf("could not restart setup: %s", resp.Status)
				}
				form.Set("username", "owner@other.example")
			case "discover":
				if resp.StatusCode != http.StatusUnprocessableEntity {
					t.Fatalf("discovery failure answered %s", resp.Status)
				}
			case "finish":
				if resp.StatusCode != status || resp.Header.Get(redirect) != a.Path("auth.login") {
					t.Fatalf("setup did not return to login: %s, %s=%q", resp.Status, redirect, resp.Header.Get(redirect))
				}
				form = posted
			}
		}
		if a.Server.NeedsSetup() || len(a.Server.Logins()) != 0 {
			t.Fatal("setup remained open or signed in an account")
		}
		if partial && len(a.Server.Domains()) != 2 {
			t.Fatal("finishing setup lost a pending domain")
		}
		if resp := c.Post(t, "auth.setup", form); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("old owner code can still configure the instance: %s", resp.Status)
		}
		c.SignIn(t, User)
		if resp := c.Get(t, "settings.profile"); resp.StatusCode != http.StatusOK {
			t.Fatalf("configured provider cannot sign in normally: %s", resp.Status)
		}
	}
}

func hostOnly(addr string) string { host, _, _ := net.SplitHostPort(addr); return host }

func portOnly(addr string) string { _, port, _ := net.SplitHostPort(addr); return port }

// Setup saves one provider when every account the operator staged sits on the
// same server, and that provider then signs in a username with no domain.
func TestSetupSavesOneProviderAndSignsInWithoutADomain(t *testing.T) {
	secure := setupTrust(t)
	if secure == nil {
		return
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	fs := flag.NewFlagSet("alborz", flag.ContinueOnError)
	fs.String("config", path, "")
	cfg, err := config.Load(fs, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	a := Alborz(t, Unconfigured(), SaveSetup(cfg.SaveSetup))
	form := setupTLSForm(t, secure)
	form.Set("setup-code", a.Server.SetupCode())
	if resp := a.Client().Post(t, "auth.setup", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("setup answered %s: %s", resp.Status, NoticeBar(resp.Text))
	}
	var saved struct {
		Provider struct{ IMAP, SMTP string } `toml:"provider"`
	}
	if _, err := toml.DecodeFile(path, &saved); err != nil {
		t.Fatal(err)
	}
	imap := "imaps://" + form.Get("imap-host") + ":" + form.Get("imap-port")
	smtp := "smtps://" + form.Get("smtp-host") + ":" + form.Get("smtp-port")
	if saved.Provider.IMAP != imap || saved.Provider.SMTP != smtp {
		t.Fatalf("saved provider %v, want %s and %s", saved.Provider, imap, smtp)
	}
	for _, user := range []string{ProviderUser, User} {
		c := a.Client()
		c.SignIn(t, user)
		if resp := c.Get(t, "settings.profile"); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s cannot sign in to the provider: %s", user, resp.Status)
		}
	}
}

func setupTLSForm(t *testing.T, secure *tls.Config) url.Values {
	t.Helper()
	imap := setupTLSProxy(t, secure, IMAP(t).Addr)
	smtp := setupTLSProxy(t, secure, SMTP(t).Addr)
	imapHost, imapPort, _ := net.SplitHostPort(imap)
	smtpHost, smtpPort, _ := net.SplitHostPort(smtp)
	return url.Values{
		"action": {"finish"}, "username": {User},
		"imap-host": {imapHost}, "imap-port": {imapPort}, "imap-security": {"imaps"},
		"smtp-host": {smtpHost}, "smtp-port": {smtpPort}, "smtp-security": {"smtps"},
	}
}

func setupTLSProxy(t *testing.T, secure *tls.Config, upstream string) string {
	t.Helper()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", secure)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				remote, err := net.Dial("tcp", upstream)
				if err != nil {
					return
				}
				defer remote.Close()
				go func() { io.Copy(remote, conn); remote.Close() }()
				io.Copy(conn, remote)
			}()
		}
	}()
	return listener.Addr().String()
}
