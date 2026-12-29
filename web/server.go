package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"net/mail"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"git.mehdix.org/alborz"
)

// Server is alborz as the web serves it.
type Server struct {
	*alborz.Server

	routes routes
	// serving is set once the routes are final.
	serving bool
	// dirty says templates or bundles changed since the last load.
	dirty bool

	funcs template.FuncMap
	// loaded is what a reload swaps: the templates and custom.css.
	loaded atomic.Pointer[loaded]

	// trusted are the proxies whose X-Forwarded-For names the reader and X-Forwarded-Proto the scheme.
	trusted []netip.Prefix
	// projectURL is where the footer's name links; strictNotices fails a POST that redirects saying nothing.
	projectURL    string
	strictNotices bool

	// OnAccountReady is called when an account signs in.
	OnAccountReady []AccountReadyFunc

	// additions are what features add to another's pages, by the type the page hands them (Extend).
	additions map[reflect.Type][]any
	// OnServers puts each feature's servers among the account's.
	OnServers []func(*Context, *Servers) error
	// Searchers are the sections the search across sections asks, in the order it shows them.
	Searchers []Searcher

	// Status are the segments the status bar offers, in the order it draws them.
	Status []Segment
	// Addons are the add-ons on offer.
	Addons []Addon

	// Suggest offers addresses to write to.
	Suggest []func(*Context) []string

	// OnSent hears of a message that left, from the account that sent it, with everyone it went to.
	OnSent []func(*Context, *alborz.Login, []*mail.Address) error

	// Trash is the collections' trash, whose account choice the General page keeps (ADR 112).
	Trash TrashSwitch

	assetsMu sync.Mutex
	assets   map[string]assetStamp

	// Sessions are the browsers signed in.
	Sessions *Sessions

	// files is the templates tree: read from disk in debug mode, so an edit shows on reload, else embedded.
	files fs.FS
	// bundles are presentation trees registered by the add-ons in this build.
	bundles []AddonBundle

	// base is the stylesheet every theme overlays, standing in for a theme when none is chosen.
	base   Theme
	themes []Theme
}

type loaded struct {
	renderer *renderer
	// urlErr is what checking the templates' url calls found; the same for every
	// server sharing this renderer.
	urlErr error
	// custom is the deployment's own stylesheet, loaded last so it can override the theme without forking it.
	custom      []byte
	customStamp string
}

// TrashSwitch is the trash choice an account keeps with its collections.
type TrashSwitch interface {
	TrashOff(account string) (bool, error)
	SetTrashOff(account string, off bool) error
}

// Options are alborz's, and what the web adds.
type Options struct {
	alborz.Options
	// TrustedProxies are the addresses or CIDR ranges of the proxies in front, whose X-Forwarded-For names the reader and X-Forwarded-Proto the scheme.
	TrustedProxies []string
	// ProjectURL is where the footer's name links; empty prints the name alone.
	ProjectURL string
	// StrictNotices fails an action that redirects with no notice instead of only logging it.
	StrictNotices bool
}

// New creates a new server; funcs are the functions the templates call, beside url.
func New(logger *log.Logger, options Options, funcs template.FuncMap) (*Server, error) {
	var trusted []netip.Prefix
	for _, p := range options.TrustedProxies {
		prefix, err := netip.ParsePrefix(p)
		if err != nil {
			a, aerr := netip.ParseAddr(p)
			if aerr != nil {
				return nil, fmt.Errorf("invalid trusted proxy %q: %v", p, aerr)
			}
			prefix = netip.PrefixFrom(a, a.BitLen())
		}
		trusted = append(trusted, prefix.Masked())
	}
	core, err := alborz.New(logger, options.Options)
	if err != nil {
		return nil, err
	}
	s := &Server{Server: core, assets: make(map[string]assetStamp), trusted: trusted,
		projectURL: options.ProjectURL, strictNotices: options.StrictNotices,
		routes: routes{mux: http.NewServeMux(), names: map[string]string{}}}
	s.files = os.DirFS(templatesDir)
	if !options.Debug {
		files, err := fs.Sub(alborz.Templates, templatesDir)
		if err != nil {
			return nil, err
		}
		s.files = files
	}
	if s.base, s.themes, err = readThemes(s.files); err != nil {
		return nil, err
	}
	s.additions = map[reflect.Type][]any{}
	s.Sessions = newSessions(core.SessionRecords, core.Pushes)
	core.KeepLogin = s.keepLogin
	// Kept as given so identical static funcs share one parsed renderer; url is
	// bound per route snapshot in load.
	s.funcs = funcs
	s.dirty = true
	return s, nil
}

// Handler serves the routes mounted; a route or template link that cannot work stops it.
func (s *Server) Handler() (http.Handler, error) {
	if err := errors.Join(s.routes.errs...); err != nil {
		return nil, err
	}
	if s.dirty || s.loaded.Load() == nil {
		if err := s.load(); err != nil {
			return nil, err
		}
		s.dirty = false
	}
	if l := s.loaded.Load(); l != nil && l.urlErr != nil {
		return nil, l.urlErr
	}
	s.serving = true
	return s.routes.mux, nil
}

// Base is the path under the host's root every route sits below: the path of
// PublicURL, empty at the root. A public URL of https://host/app serves every
// route below /app/, and every emitted route address carries the prefix.
func (s *Server) Base() string {
	if s.PublicURL == nil {
		return ""
	}
	return s.PublicURL.Path
}

// EscapedBase is Base as a served path spells it, for trimming and for hrefs a
// template builds by hand: Base() is decoded, which a request path never matches
// nor an attribute safely holds when the base holds a character that escapes.
func (s *Server) EscapedBase() string {
	if s.PublicURL == nil {
		return ""
	}
	return s.PublicURL.EscapedPath()
}

// PageSegments is the request's path as the page sees it, below the base the server
// sits at: a page served under /demo names the same segments as one at the root, so
// the shell, the rail and every path-keyed choice do not read the prefix as a
// section (ADR 111).
func (s *Server) PageSegments(escapedPath string) []string {
	path := strings.TrimPrefix(escapedPath, s.EscapedBase())
	if path == "" {
		// An empty Path would break every "index Path 0" the shell draws with.
		path = "/"
	}
	return strings.Split(path, "/")[1:]
}

// TrustedProxies lists the proxies in front as configured, a lone address without its prefix length.
func (s *Server) TrustedProxies() []string {
	proxies := make([]string, len(s.trusted))
	for i, p := range s.trusted {
		proxies[i] = p.String()
		if p.IsSingleIP() {
			proxies[i] = p.Addr().String()
		}
	}
	return proxies
}

func (s *Server) trusts(ip netip.Addr) bool {
	for _, n := range s.trusted {
		if n.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

func (s *Server) renderer() *renderer { return s.loaded.Load().renderer }

func (s *Server) load() error {
	names := maps.Clone(s.routes.names)
	funcs := maps.Clone(s.funcs)
	if funcs == nil {
		funcs = template.FuncMap{}
	}
	funcs["url"] = func(name string, values ...any) (string, error) {
		return pathFrom(names, name, values...)
	}
	shared, err := cachedRenderer(s.files, s.bundles, s.funcs, funcs, names)
	if err != nil {
		return fmt.Errorf("failed to load templates: %v", err)
	}
	renderer := shared.renderer
	for _, t := range s.themes {
		for _, layer := range t.Scene {
			if renderer.partials.Lookup("scene-"+layer) == nil {
				return fmt.Errorf("theme %s: no scene layer %q", t.Name, layer)
			}
		}
	}
	// Once serving, a template linking nowhere is refused before it replaces a working one.
	if s.serving && shared.urlErr != nil {
		return shared.urlErr
	}
	custom, err := os.ReadFile(filepath.Join(filepath.Dir(s.DataPath), customCSS))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.loaded.Store(&loaded{renderer: renderer, urlErr: shared.urlErr, custom: custom, customStamp: stampOf(custom)})
	return nil
}

// Reload reads the templates and custom.css from disk again.
func (s *Server) Reload() error {
	s.Logger().Printf("Reloading templates and custom.css")
	err := s.load()
	if err == nil {
		s.dirty = false
	}
	return err
}

const (
	themeCookieName    = "alborz_theme"
	alignCookieName    = "alborz_align"
	textSizeCookieName = "alborz_text"
	// timezoneCookieName is written by the page: only the browser knows its zone.
	timezoneCookieName = "alborz_tz"
)

const (
	preferenceCookieLife = 365 * 24 * time.Hour
)

func (s *Server) hasTheme(name string) bool {
	return slices.ContainsFunc(s.themes, func(t Theme) bool { return t.Name == name })
}

const (
	customCSS = "custom.css"
	// templatesDir is the tree's place in the source, where debug mode reads it.
	templatesDir = "templates"
)

type assetStamp struct {
	key     string
	stamp   string
	content []byte
	// css is the inlined sheets' cached template.CSS, so a render copies no bytes.
	css template.CSS
}

var aLongTimeAgo = time.Unix(233431200, 0)

// Relocate makes the page load path whole instead of the piece it asked for.
func (ctx *Context) Relocate(path string) error {
	ctx.Response().Header().Set("HX-Redirect", path)
	return ctx.NoContent(http.StatusOK)
}

// Redraw answers a piece whose row left its list: the list at path is swapped into main where the reader is,
// with no step in history, and the notice comes with it (ADR 13).
func (ctx *Context) Redraw(path string) error {
	at, _ := json.Marshal(map[string]string{"path": path, "target": "#main", "swap": "innerHTML show:none", "push": "false"})
	ctx.Response().Header().Set("HX-Location", string(at))
	return ctx.NoContent(http.StatusOK)
}

// Origin is where alborz is reached from outside: -public-url, else this request's address.
func (ctx *Context) Origin() string {
	if u := ctx.Server.PublicURL; u != nil {
		return u.Scheme + "://" + u.Host
	}
	return ctx.Scheme() + "://" + ctx.Request().Host
}

// Behind a TLS-terminating proxy the request is plain HTTP; Scheme consults the forwarded protocol.
func (ctx *Context) secureCookies() bool {
	return ctx.Scheme() == "https"
}

func (ctx *Context) cookie(name, value string, life time.Duration) *http.Cookie {
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		// Lax, not Strict: Strict withholds the cookie from an installed PWA's cold launch, which then opens signed out.
		SameSite: http.SameSiteLaxMode,
		Secure:   ctx.secureCookies(),
	}
	switch {
	case value == "":
		c.Expires = aLongTimeAgo
	case life > 0:
		c.Expires = time.Now().Add(life)
	}
	return c
}

// AssetURL stamps a theme asset's URL with a digest of its content, so a changed file changes its URL.
func (s *Server) AssetURL(name string) string {
	if stamp := s.assetStamp(name); stamp != "" {
		return s.mustPath("core.asset", name) + "?v=" + stamp
	}
	return s.mustPath("core.asset", name)
}

// The shell's fetched files; the two stylesheets ride inline in the page instead.
var shellAssets = []string{"scheme.js", "session-lock.js", "app.js",
	"favicon-32x32.png", "icon-192.png", "icon-512.png"}

// appAssets are the shell's scripts, concatenated into the one app.js a page loads: htmx and
// helpers run at once, the rest wait for idle so they stay off the first paint.
var appAssets = [2][]string{
	{"htmx.js", "helpers.js"},
	{"event-edit.js", "keys.js", "phone.js", "gestures.js", "tour.js"},
}

// bundleScripts joins the shell's scripts: the eager pair as written, then the rest inside one
// idle callback. The key stats every source so a changed script changes app.js's digest.
func bundleScripts(files fs.FS) ([]byte, string, error) {
	var out bytes.Buffer
	var key strings.Builder
	idle := false
	for group := range appAssets {
		for _, name := range appAssets[group] {
			info, err := fs.Stat(files, path.Join("assets", name))
			if err != nil {
				return nil, "", err
			}
			fmt.Fprintf(&key, "%s:%d.%d;", name, info.ModTime().UnixNano(), info.Size())
			raw, err := fs.ReadFile(files, path.Join("assets", name))
			if err != nil {
				return nil, "", err
			}
			if group == 1 {
				if !idle {
					out.WriteString("const alborzIdle = window.requestIdleCallback || (fn => setTimeout(fn, 200));\nalborzIdle(() => {\n")
					idle = true
				} else {
					out.WriteString("\n")
				}
			}
			out.Write(raw)
		}
		if group == 1 {
			out.WriteString("\n});\n")
		}
	}
	return out.Bytes(), key.String(), nil
}

// A page carries the digest so a tab on an older shell can tell and load the page whole.
// shellHeader names the shell an answer was built for (ADR 19).
const shellHeader = "Alborz-Shell"

func (s *Server) shell() ([]string, string) {
	urls := make([]string, 0, len(shellAssets)+len(s.bundles)+1)
	version := sha256.New()
	for _, name := range shellAssets {
		u := s.AssetURL(name)
		urls = append(urls, u)
		version.Write([]byte(u))
	}
	for _, u := range s.addonStyles() {
		urls = append(urls, u)
		version.Write([]byte(u))
	}
	// The two sheets ride inline in the page, so their digests join the shell's:
	// a CSS-only deploy must still bump Alborz-Shell and the worker's version.
	_, css := s.styleCSS()
	_, pr := s.printCSS()
	version.Write([]byte(css))
	version.Write([]byte(pr))
	return urls, hex.EncodeToString(version.Sum(nil))[:12]
}

// A file is read again when its mtime or size changes, so a CSS edit in debug mode shows on reload.
func (s *Server) assetStamp(name string) string {
	if name == customCSS {
		return s.loaded.Load().customStamp
	}
	if name == "style.css" {
		_, stamp := s.styleCSS()
		return stamp
	}
	if name == "app.js" {
		_, stamp := s.appJS()
		return stamp
	}
	files, file, ok := s.assetSource(name)
	if !ok {
		return ""
	}
	info, err := fs.Stat(files, file)
	if err != nil {
		return ""
	}
	key := fmt.Sprintf("%d.%d", info.ModTime().UnixNano(), info.Size())

	s.assetsMu.Lock()
	defer s.assetsMu.Unlock()
	if e, ok := s.assets[name]; ok && e.key == key {
		return e.stamp
	}

	content, err := fs.ReadFile(files, file)
	if err != nil {
		return ""
	}
	stamp := stampOf(content)
	s.assets[name] = assetStamp{key: key, stamp: stamp}
	return stamp
}

func (s *Server) styleCSS() ([]byte, string) {
	s.assetsMu.Lock()
	defer s.assetsMu.Unlock()
	return s.bundleStyleCSS()
}

// bundleStyleCSS caches the sheet under its import key; the caller holds assetsMu.
func (s *Server) bundleStyleCSS() ([]byte, string) {
	_, key, err := styleImports(s.files)
	if err != nil {
		return nil, ""
	}
	if e, ok := s.assets["style.css"]; ok && e.key == key {
		return e.content, e.stamp
	}
	content, key, err := bundleStylesheet(s.files)
	if err != nil {
		return nil, ""
	}
	stamp := stampOf(content)
	s.assets["style.css"] = assetStamp{key: key, stamp: stamp, content: content, css: template.CSS(string(content))}
	return content, stamp
}

// shellCSS is the shell's stylesheet, inlined into the head; the bundled
// result is cached under its import key, so a render never rescans the
// imports unless a source changed (debug mode picks edits up, as styleCSS does).
func (s *Server) shellCSS() template.CSS {
	s.assetsMu.Lock()
	defer s.assetsMu.Unlock()
	s.bundleStyleCSS()
	return s.assets["style.css"].css
}

// printCSS is the print sheet, inlined into the head. It caches like the other
// assets, keyed on mtime and size, so an edit in debug mode is picked up.
func (s *Server) printCSS() (template.CSS, string) {
	s.assetsMu.Lock()
	defer s.assetsMu.Unlock()
	file := path.Join("assets", "print.css")
	info, err := fs.Stat(s.files, file)
	if err != nil {
		return "", ""
	}
	key := fmt.Sprintf("%d.%d", info.ModTime().UnixNano(), info.Size())
	if e, ok := s.assets["print.css"]; ok && e.key == key {
		return e.css, e.stamp
	}
	raw, err := fs.ReadFile(s.files, file)
	if err != nil {
		return "", ""
	}
	stamp := stampOf(raw)
	s.assets["print.css"] = assetStamp{key: key, stamp: stamp, content: raw, css: template.CSS(string(raw))}
	return s.assets["print.css"].css, stamp
}

// appJS is the shell's one script bundle, cached like style.css.
func (s *Server) appJS() ([]byte, string) {
	content, key, err := bundleScripts(s.files)
	if err != nil {
		return nil, ""
	}
	s.assetsMu.Lock()
	defer s.assetsMu.Unlock()
	if e, ok := s.assets["app.js"]; ok && e.key == key {
		return e.content, e.stamp
	}
	stamp := stampOf(content)
	s.assets["app.js"] = assetStamp{key: key, stamp: stamp, content: content}
	return content, stamp
}

// assetSource maps a shared asset URL to the owning embedded tree.
func (s *Server) assetSource(name string) (fs.FS, string, bool) {
	if after, ok := strings.CutPrefix(name, "addons/"); ok {
		segment, rest, ok := strings.Cut(after, "/")
		if !ok || rest == "" {
			return nil, "", false
		}
		for _, bundle := range s.bundles {
			if bundle.Name == segment {
				return bundle.Files, path.Join("assets", rest), true
			}
		}
		return nil, "", false
	}
	return s.files, path.Join("assets", name), true
}

func stampOf(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:4])
}

func redirectToLogin(ctx *Context) error {
	if unasked(ctx) {
		return ctx.NoContent(http.StatusNoContent)
	}
	path, to := ctx.Request().URL.Path, ctx.Path("auth.login")
	// Only a GET can be resumed after login; a POST-only route must not be replayed as a GET.
	if ctx.Request().Method == http.MethodGet && path != ctx.Path("mail.home") && path != to {
		to += "?next=" + QueryValue(ctx.Request().URL.String())
	}
	// Signing in takes the window; followed by htmx, it would land inside the piece asked for.
	if ctx.Fragment() {
		return ctx.Relocate(to)
	}
	return ctx.FoundRedirect(to)
}

// A reader told "internal error" checks their password, so this names the server, where it is and why.
func renderUpstreamDown(ctx *Context, cause alborz.UpstreamError) error {
	type upstreamRenderData struct {
		BaseRenderData
		Said  string
		Retry string
	}
	data := upstreamRenderData{
		BaseRenderData: *NewBaseRenderData(ctx),
		Said:           ctx.Unanswered(cause),
		Retry:          ctx.Request().URL.RequestURI(),
	}
	data.WithTitle(ctx.Tf("upstream.title", ctx.T("upstream."+cause.Service)))
	return ctx.Render(http.StatusBadGateway, "upstream", &data)
}

// OnAccountReady runs when an account is signed in, including one restored from remembered credentials.
type AccountReadyFunc func(*Context, *alborz.Login)

// Extend adds a feature's part to another feature's page: every page that hands its readers a T runs add.
func Extend[T any](s *Server, add func(*Context, T) error) {
	k := reflect.TypeFor[T]()
	s.additions[k] = append(s.additions[k], add)
}

// Extended runs what the features added to pages that hand them a T, in the order they were added.
func Extended[T any](ctx *Context, page T) error {
	for _, add := range ctx.Server.additions[reflect.TypeFor[T]()] {
		if err := add.(func(*Context, T) error)(ctx, page); err != nil {
			return err
		}
	}
	return nil
}
