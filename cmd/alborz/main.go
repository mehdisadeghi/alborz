package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
	// Calendars name zones the host may not hold, such as US/Central on
	// a system without tzdata-legacy; the host's database still comes first.
	_ "time/tzdata"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/cmd/alborz/app"
	"git.mehdix.org/alborz/internal/config"
)

// serveProfiles listens only locally: a heap profile holds passwords and mail. The close func shuts
// the listener at shutdown.
func serveProfiles(addr string) (func() error, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip, err := netip.ParseAddr(host); host != "localhost" && (err != nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("the profiles hold the process's memory; give a loopback address such as localhost:6060")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { log.Printf("profiles: %v", server.Serve(ln)) }()
	return server.Close, nil
}

func main() {
	err := run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr)
	var usage usageError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.As(err, &usage):
		// The flags said what was wrong, with the usage.
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "alborz: %v\n", err)
		os.Exit(1)
	}
}

// usageError is a command line the flags refused, already said with the usage.
type usageError struct{ error }

var addonFlags []func(*flag.FlagSet, *app.Options) func()

// run serves alborz until ctx ends or a signal stops it; lookup supplies the environment, and the
// writers take what it announces and what it logs.
func run(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("alborz", flag.ContinueOnError)
	fs.SetOutput(stdout)
	var (
		addr        string
		profileAddr string
		proxies     string
		errorPrefix string
		options     app.Options
	)
	options.Addons = make(map[string]any)
	fs.String("config", "", "configuration file (or LBRZ_CONFIG); none disables file loading")
	fs.StringVar(&addr, "addr", ":1323", "listening address")
	fs.StringVar(&profileAddr, "pprof", "",
		"loopback address serving Go's profiles, the goroutine leak profile among them; unset serves none")
	fs.BoolVar(&options.Debug, "debug", false, "enable debug logs, and read templates and assets from ./templates")
	fs.BoolVar(&options.PrivateServices, "private-services", false,
		"let an account name a calendar or contacts server on plain HTTP or a private address")
	fs.StringVar(&proxies, "trusted-proxy", "",
		"comma-separated addresses or CIDR ranges of the proxies in front of alborz, whose X-Forwarded-For names the reader and X-Forwarded-Proto the scheme; unset takes the connection's own")
	fs.StringVar(&options.PublicURL, "public-url", "",
		"where readers reach alborz, such as https://mail.example.org or https://example.org/app, for links in mail and addresses shown to other clients (or $LBRZ_PUBLIC_URL); unset uses each request's own")
	// The environment keeps the key out of the process list.
	fs.StringVar(&options.LoginKey, "login-key", "", "key sealing what alborz keeps, 32 bytes in base64 (or $LBRZ_LOGIN_KEY); generated for a fresh installation")
	fs.BoolVar(&options.Cache, "cache", true,
		"keep what the servers answered, so pages open without asking again; false asks every time and keeps nothing")
	fs.StringVar(&options.DataDir, "data-dir", ".",
		"directory keeping alborz.db: remembered logins and settings, sealed under the login key, and the calendars and address books kept here")
	fs.StringVar(&options.ProjectURL, "project-url", "",
		"where the footer's project name links; unset prints the name alone")
	fs.StringVar(&errorPrefix, "error-prefix", "",
		"prefix leading the lines alborz failed at, such as <3> , the syslog level for an error, which a journal reads as one (or $LBRZ_ERROR_PREFIX); unset writes plain lines")
	var addonValues []func()
	for _, register := range addonFlags {
		addonValues = append(addonValues, register(fs, &options))
	}
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: alborz [options...] [upstreams...]

Configuration: LBRZ_* environment > explicit CLI > TOML file > defaults.
Without mail servers, open the setup address and enter the owner code printed
after startup. Setup saves server settings to the configuration file.

Plain imap[s]://, smtp[s]://, sieve://, https://, poppassd:// or +insecure URLs
configure a single provider accepting logins of any domain, the username
passed through as typed. Each domain argument serves one mail domain and
logins are only accepted for the listed domains there: a bare domain uses
SRV auto-discovery, and explicit upstreams are given as repeated domain=url
arguments. The two forms may be combined: a domain's logins go to its own
servers, every other address goes to the provider, e.g.:

  alborz example.org example.com=imaps://mail.example.com



`)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return err
	} else if err != nil {
		return usageError{err}
	}
	var emptyKey bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "login-key" && f.Value.String() == "" {
			emptyKey = true
		}
	})
	cfg, err := config.Load(fs, lookup)
	if err != nil {
		return err
	}
	if err := config.ApplyEnvironment(fs, lookup); err != nil {
		return err
	}
	if emptyKey && options.LoginKey == "" {
		return errors.New("-login-key is empty")
	}
	for _, apply := range addonValues {
		apply()
	}
	if err := cfg.Servers(&options.Options.Options, fs.Args(), lookup); err != nil {
		return err
	}
	if key, present := lookup("LBRZ_LOGIN_KEY"); present && key == "" {
		return errors.New("LBRZ_LOGIN_KEY is empty")
	}
	if err := cfg.EnsureKey(&options.Options.Options); err != nil {
		return err
	}
	options.SaveSetup = cfg.SaveSetup
	options.TrustedProxies = strings.FieldsFunc(proxies, func(r rune) bool { return r == ',' || r == ' ' })
	if options.Cache {
		dir, err := os.UserCacheDir()
		if err != nil {
			return fmt.Errorf("no cache directory: %v; set $XDG_CACHE_HOME or run with -cache=false", err)
		}
		options.CacheDir = filepath.Join(dir, alborz.AppName)
	}
	if profileAddr != "" {
		stop, err := serveProfiles(profileAddr)
		if err != nil {
			return fmt.Errorf("-pprof %s: %v", profileAddr, err)
		}
		defer func() { _ = stop() }()
	}

	logger := log.New(stderr, "", log.LstdFlags)
	// The prefix must lead the line for a supervisor reading a log level to see it, so it comes first
	// and the time follows.
	options.ErrorLog = log.New(stderr, errorPrefix, log.LstdFlags)
	s, handler, err := app.New(logger, options)
	if err != nil {
		return err
	}
	defer s.Close()

	// Bind before announcing, so the prologue is true.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		ln.Close()
		return err
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	base := "http://" + net.JoinHostPort(host, port)
	fmt.Fprint(stdout, alborz.Prologue)
	if s.NeedsSetup() {
		fmt.Fprintf(stdout, "First-run setup: %s/setup\nOwner setup code: %s\nKeep this code private: it authorizes the instance's initial configuration.\n",
			base, s.SetupCode())
	}
	fmt.Fprintf(stdout, "Listening on %s\n", base)

	server := newServer(handler)
	server.RegisterOnShutdown(s.Changes.Close)
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, processSignals()...)
	defer signal.Stop(sigs)
	for stop := false; !stop; {
		select {
		case err := <-served:
			return err
		case <-ctx.Done():
			stop = true
		case sig := <-sigs:
			if !isReloadSignal(sig) {
				stop = true
				break
			}
			if err := s.Reload(); err != nil {
				logger.Printf("Failed to reload server: %v", err)
			}
		}
	}

	fmt.Fprintln(os.Stderr, "alborz: shutting down (up to 5s for active requests; interrupt again to force)")
	go func() {
		<-sigs
		fmt.Fprintln(os.Stderr, "alborz: forced exit")
		os.Exit(1)
	}()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return server.Shutdown(shutdown)
}

// newServer bounds what a client may hold open: the request headers, a connection between requests,
// and a body or a response in flight. The write bound covers the longest export; the event stream
// extends its own deadline while it writes, so a live stream is never truncated.
func newServer(handler http.Handler) *http.Server {
	return &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute,
		WriteTimeout: time.Hour, IdleTimeout: 3 * time.Minute}
}
