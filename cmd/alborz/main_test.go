package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/alborztest"
	configfile "git.mehdix.org/alborz/internal/config"
)

const testLoginKey = "YLZFnivEgqo-9cIJcqU6wOS7LhhCrXtgxRvYHoQ6NmA="

func startAndStop(t *testing.T, addr, key string, upstreams ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var output bytes.Buffer
	args := append([]string{"-config", filepath.Join(t.TempDir(), "config.toml"), "-addr", addr, "-cache=false", "-data-dir", t.TempDir()}, upstreams...)
	err := run(ctx, args, func(name string) (string, bool) {
		if name == "LBRZ_LOGIN_KEY" {
			return key, key != ""
		}
		return "", false
	}, &output, io.Discard)
	return output.String(), err
}

func TestUnconfiguredInstanceAnnouncesOwnerSetupAfterBinding(t *testing.T) {
	output, err := startAndStop(t, "127.0.0.1:0", testLoginKey)
	if err != nil {
		t.Fatal(err)
	}
	var address, code string
	for line := range strings.SplitSeq(output, "\n") {
		if value, found := strings.CutPrefix(line, "First-run setup: "); found {
			address = value
		}
		if value, found := strings.CutPrefix(line, "Owner setup code: "); found {
			code = value
		}
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Port() == "0" || u.Path != "/setup" || u.RawQuery != "" {
		t.Fatalf("setup address is not the bound local listener: %q (%v)", address, err)
	}
	if code == "" || strings.Contains(address, code) {
		t.Fatal("owner code must be printed separately from the setup URL")
	}
	if strings.Contains(output, testLoginKey) {
		t.Fatal("startup output disclosed the login key")
	}
}

func TestConfiguredInstanceDoesNotAnnounceSetup(t *testing.T) {
	imap := alborztest.IMAP(t)
	output, err := startAndStop(t, "127.0.0.1:0", testLoginKey, imap.Upstream())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "First-run setup:") || strings.Contains(output, "Owner setup code:") {
		t.Fatal("a configured instance offered setup")
	}
}

func TestSetupGeneratesAndReusesLoginKey(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.toml")
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	args := []string{"-config", config, "-data-dir", dir, "-addr", "127.0.0.1:0", "-cache=false"}
	lookup := func(string) (string, bool) { return "", false }
	var output bytes.Buffer
	if err := run(ctx, args, lookup, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(before, []byte("login-key = \"")) {
		t.Fatal("configuration has no generated key")
	}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.String("config", config, "")
	fs.String("login-key", "", "")
	cfg, err := configfile.Load(fs, lookup)
	if err != nil {
		t.Fatal(err)
	}
	domains := map[string]alborz.DomainConfig{
		"example.invalid": {"imap": "imaps://127.0.0.1:1", "smtp": "smtps://127.0.0.1:1"},
		"other.invalid":   {"imap": "imaps://127.0.0.1:2", "smtp": "smtps://127.0.0.1:2"},
	}
	if err := cfg.SaveSetup(alborz.SetupConfig{Domains: domains}, alborz.SetupSite{}); err != nil {
		t.Fatal(err)
	}
	before, err = os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := run(ctx, args, lookup, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "Owner setup code:") {
		t.Fatal("restart lost configured servers")
	}
	after, err := os.ReadFile(config)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("restart changed the configuration")
	}
	reloaded, err := configfile.Load(fs, lookup)
	if err != nil {
		t.Fatal(err)
	}
	var options alborz.Options
	if err := reloaded.Servers(&options, nil, lookup); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(options.Domains, domains) {
		t.Fatalf("restart lost configured domains: %v", options.Domains)
	}
}

func TestFailedBindDoesNotAnnounceSetup(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { occupied.Close() })
	output, err := startAndStop(t, occupied.Addr().String(), testLoginKey)
	var network *net.OpError
	if !errors.As(err, &network) || network.Op != "listen" {
		t.Fatalf("occupied address returned %v", err)
	}
	if strings.Contains(output, "First-run setup:") || strings.Contains(output, "Owner setup code:") {
		t.Fatal("setup was announced before the listener could bind")
	}
}

// A read or write limit would cut uploads and the event stream short.
func TestServerLimitsOnlyHeadersAndIdleConnections(t *testing.T) {
	s := newServer(nil)
	if s.ReadHeaderTimeout <= 0 || s.IdleTimeout <= 0 {
		t.Errorf("header limit %v, idle limit %v; want both set", s.ReadHeaderTimeout, s.IdleTimeout)
	}
	if s.ReadTimeout != 0 || s.WriteTimeout != 0 {
		t.Errorf("read limit %v, write limit %v; want none", s.ReadTimeout, s.WriteTimeout)
	}
}

// syncWriter is a buffer a serving goroutine writes while the test reads.
type syncWriter struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// The flag wires the prefix to the logger, so a failure of alborz's own leads its line as a supervisor
// reading a log level sees it.
func TestErrorPrefixLeadsTheFailureLines(t *testing.T) {
	imap := alborztest.IMAP(t)
	config, dataDir := filepath.Join(t.TempDir(), "config.toml"), t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	var out, logged syncWriter
	serve := make(chan error, 1)
	go func() {
		serve <- run(ctx, []string{"-config", config, "-addr", "127.0.0.1:0", "-cache=false",
			"-data-dir", dataDir, "-login-key", testLoginKey, "-error-prefix", "<3> ",
			alborztest.Domain + "=" + imap.Upstream()},
			func(string) (string, bool) { return "", false }, &out, &logged)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-serve; err != nil {
			t.Error(err)
		}
	})
	base, deadline := "", time.Now().Add(10*time.Second)
	for base == "" {
		for line := range strings.SplitSeq(out.String(), "\n") {
			if rest, found := strings.CutPrefix(line, "Listening on "); found {
				base = rest
			}
		}
		if base == "" && time.Now().After(deadline) {
			t.Fatalf("alborz did not say its listening address: %s", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Jar: jar, Timeout: 20 * time.Second}
	resp, err := c.PostForm(base+"/login", url.Values{"username": {alborztest.User}, "password": {alborztest.Password}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	req, err := http.NewRequest("POST", base+"/compose", strings.NewReader(url.Values{"to": {"friend@example.org"}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	c.CloseIdleConnections()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("a form posted without its multipart type answered %s, want 500", resp.Status)
	}
	if !regexp.MustCompile(`(?m)^<3> .+POST /compose:`).MatchString(logged.String()) {
		t.Errorf("the failure did not lead its line as an error: %s", logged.String())
	}
}
