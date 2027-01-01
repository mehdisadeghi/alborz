package web

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"text/template/parse"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/internal/calsys"
	"git.mehdix.org/alborz/internal/dates"
	"git.mehdix.org/alborz/internal/lang"
	"git.mehdix.org/alborz/internal/locale"
)

// GlobalRenderData contains data available in all templates.
type GlobalRenderData struct {
	// Path holds the escaped path segments, so a "/" inside a segment stays one segment.
	Path []string
	// Base is the path under the host's root every route sits below, escaped as a
	// served path spells it; empty at the root.
	Base string
	URL  *url.URL

	LoggedIn bool
	// SearchViews are the header search's filter menu.
	SearchViews []FilterRow

	Username string
	Accounts []Account

	Title string

	// Asset builds a theme asset's version-stamped URL.
	Asset func(name string) string

	Notice *Notice

	// Shell is the digest of what the head loads.
	Shell string
	// LockSeconds is the idle time before the session locks, zero without a passkey.
	LockSeconds int
	// SessionID scopes cross-tab lock signals; it is an identifier, never the cookie's secret.
	SessionID string
	// Swipes is the resolved row gesture mapping, carried by every main render and swap.
	Swipes string
	// Revision names the running binary.
	Revision string
	// Brand is the product's name as a person reads it.
	Brand string
	// ProjectURL is where the footer's name links; empty prints the name as text.
	ProjectURL string
	// Language is the explicit choice, empty while following the browser.
	Language        string
	LanguageChoices []locale.Choice
	// Languages are the header's language menu: Auto, then each language in its own name.
	Languages []FilterRow
	// Primary is the calendar the page counts in, Secondary the one glossed beside it, empty for none.
	Primary   string
	Secondary string

	Timezone *time.Location
	// ZoneUnnamed says neither the settings nor the browser's script named the zone, so Timezone is UTC.
	ZoneUnnamed bool

	FirstDayOfWeek time.Weekday

	Unified bool

	AlignByScript    bool
	HideAccountNames bool

	PhoneBar bool

	// URLAccount keeps links pointing into the request's account; empty otherwise.
	URLAccount string

	From string
	// Back is where a form's Cancel goes: the page it was opened from (next), else the list (From).
	Back string

	// Scope and Merged are the account the nav, switcher and rail follow, and whether it is all of them.
	Scope  string
	Merged bool
	// Personal marks a page of the person, in no scope (Personal).
	Personal bool
	// Item says the page shows one object; Own is its URL without From (ADR 1).
	Item bool
	Own  string

	Theme string
	// ThemeAsset is the chosen theme's asset path, including an add-on prefix when applicable.
	ThemeAsset string
	// ShellCSS is the shell's one stylesheet and PrintCSS the print sheet, inlined into the head
	// so the first paint waits on no stylesheet request.
	ShellCSS template.CSS
	PrintCSS template.CSS
	// AddonStyles are styles supplied by registered add-ons.
	AddonStyles []string

	// SchemePinned hides the scheme toggle for a theme written for one scheme only.
	SchemePinned bool
	// ThemeColors are the theme's top bar per scheme, which the browser paints under the status bar.
	ThemeColors []ThemeColor
	// Scene names the layers the theme paints behind the page.
	Scene []string

	CustomCSS bool

	// TextSize is empty for the default size.
	TextSize string
	// Accent is the chosen accent colour as #rrggbb, empty for the theme's.
	Accent string

	// StatusStart and StatusEnd name the status bar's segments turned on, by the end they sit at;
	// StatusSeconds is how often a page asks them again.
	StatusStart, StatusEnd []string
	StatusSeconds          int
	// Scripts are what the add-ons turned on load.
	Scripts []string

	Lang string

	// Swap says the page answers a swap into main: its main block, and the rail rows it moves (ADR 13).
	Swap bool
	// HasRail says the page data carries a feature rail for the shared page shell.
	HasRail bool

	// Tour is the tour open on this page, nil for none; TourStart opens it here.
	Tour      *Tour
	TourStart string
}

// Layer reports whether the theme's scene has the named layer.
func (g *GlobalRenderData) Layer(name string) bool {
	return slices.Contains(g.Scene, name)
}

// Dir is the writing direction of the UI language.
func (g *GlobalRenderData) Dir() string {
	return g.T("language.dir")
}

// AccountQuery keeps a link in the request's account.
func (g *GlobalRenderData) AccountQuery() template.URL {
	return AccountParam("?", g.URLAccount)
}

// AccountParam names the account in a link; template.URL, so the escaper normalises rather than escapes the address.
func AccountParam(sep, username string) template.URL {
	if username == "" {
		return ""
	}
	return template.URL(sep + "account=" + QueryValue(username))
}

// BaseRenderData is the base type for templates, embedded in template-specific ones.
type BaseRenderData struct {
	GlobalData GlobalRenderData
}

// Global implements RenderData.
func (brd *BaseRenderData) Global() *GlobalRenderData {
	return &brd.GlobalData
}

// T translates a namespaced string key into the UI language.
func (brd *BaseRenderData) T(key string) string {
	return locale.T(brd.GlobalData.Lang, key)
}

// Tf translates a format key and fills it in the UI language's digits.
func (brd *BaseRenderData) Tf(key string, args ...any) string {
	return locale.Tf(brd.GlobalData.Lang, key, args...)
}

func (g *GlobalRenderData) dates() dates.Reader {
	return dates.Reader{Lang: g.Lang, Loc: g.Timezone, Primary: g.Primary, Secondary: g.Secondary}
}

func (g *GlobalRenderData) Since(t time.Time) string { return g.dates().Since(t) }

func (g *GlobalRenderData) FormatDate(t time.Time) string { return g.dates().Full(t) }

func (g *GlobalRenderData) ShortDate(t time.Time) string { return g.dates().Short(t) }

// SpanDate dates a multi-day span first day – last day.
func (g *GlobalRenderData) SpanDate(first, last time.Time) string { return g.dates().Span(first, last) }

func (g *GlobalRenderData) ShortDay(t time.Time) string { return g.dates().ShortDay(t) }

// ThisYear is the year the reader's calendar counts now, in their digits.
func (g *GlobalRenderData) ThisYear() string {
	y, _, _ := g.dates().Calendar().Date(time.Now())
	return locale.Year(g.Lang, y)
}

// upstreamProject is alborz's own repository, where a page points when the operator named none.
const upstreamProject = "https://github.com/mehdisadeghi/alborz"

// ProjectLink is where alborz's source is: the URL the operator named, else the upstream repository.
func (g *GlobalRenderData) ProjectLink() string {
	if g.ProjectURL != "" {
		return g.ProjectURL
	}
	return upstreamProject
}

// ProjectHost is that link's host and path, as a page prints one.
func (g *GlobalRenderData) ProjectHost() string {
	u, err := url.Parse(g.ProjectLink())
	if err != nil {
		return g.ProjectLink()
	}
	return strings.TrimSuffix(u.Host+u.Path, "/")
}

func (g *GlobalRenderData) FormatTime(t time.Time) string { return g.dates().Clock(t) }

func (g *GlobalRenderData) InTimezone(t time.Time) time.Time { return g.dates().In(t) }

// DayRange is the search query for the reader's day of t: after the day,
// before the next, so the day itself stands between the two bounds.
func (g *GlobalRenderData) DayRange(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	day := g.dates().In(t)
	return fmt.Sprintf("after:%s before:%s", day.Format("2006-01-02"), day.AddDate(0, 0, 1).Format("2006-01-02"))
}

func (g *GlobalRenderData) WeekdayName(d time.Weekday) string { return g.dates().Weekday(d) }

func (g *GlobalRenderData) MonthName(t time.Time) string { return g.dates().Month(t) }

func (g *GlobalRenderData) ShortMonth(cal calsys.System, month int) string {
	return g.dates().ShortMonth(cal, month)
}

func (g *GlobalRenderData) DayMonth(cal calsys.System, day, month int) dates.DayMonth {
	return g.dates().DayMonth(cal, day, month)
}

func (g *GlobalRenderData) PrimaryCalendar() calsys.System { return g.dates().Calendar() }

func (g *GlobalRenderData) SecondaryCalendar(t time.Time) (calsys.System, bool) {
	return g.dates().SecondaryCalendar(t)
}

func (g *GlobalRenderData) SecondaryDate(t time.Time) string { return g.dates().SecondaryDate(t) }

func (g *GlobalRenderData) MonthYear(t time.Time) string { return g.dates().MonthYear(t) }

func (g *GlobalRenderData) MonthYearShort(t time.Time) string { return g.dates().MonthYearShort(t) }

func (g *GlobalRenderData) LongDate(t time.Time) string { return g.dates().Long(t) }

func (g *GlobalRenderData) InputDate(t time.Time) dates.Field { return g.dates().Input(t) }

func (g *GlobalRenderData) InputDateTime(t time.Time) dates.Field { return g.dates().InputTime(t) }

func (g *GlobalRenderData) DateExample(f dates.Field) string { return g.dates().Example(f) }

func (g *GlobalRenderData) DateTimeExample(f dates.Field) string { return g.dates().ExampleTime(f) }

// DateExampleIn and DateTimeExampleIn show today as a typed field in the calendar named expects it.
func (g *GlobalRenderData) DateExampleIn(calendar string) string {
	return g.dates().Example(dates.Field{Calendar: calendar})
}

func (g *GlobalRenderData) DateTimeExampleIn(calendar string) string {
	return g.dates().ExampleTime(dates.Field{Calendar: calendar})
}

// CalendarName names a calendar as the settings page does, for the second date field's caption.
func (g *GlobalRenderData) CalendarName(calendar string) string {
	return locale.T(g.Lang, calsys.Of(calendar).LabelKey())
}

func (g *GlobalRenderData) InputDay(iso string) dates.Field { return g.dates().Day(iso) }

// ContentLang names the language of interface text, empty where it matches the page.
func (g *GlobalRenderData) ContentLang(s string) string {
	return lang.OfContent(s, g.Lang)
}

// MessageLang is ContentLang for what a message itself says.
func (g *GlobalRenderData) MessageLang(s string) string {
	return lang.OfMessage(s, g.Lang)
}

// AccountLabel preserves the full stored address regardless of the other accounts.
func (g GlobalRenderData) AccountLabel(account string) string {
	return account
}

// Value receivers: templates box the global in a tuple, leaving pointer methods out of reach.
func (g GlobalRenderData) Num(n int) string { return locale.Num(g.Lang, n) }

func (g GlobalRenderData) FormatYear(n int) string { return locale.Year(g.Lang, n) }

func (g GlobalRenderData) T(key string) string { return locale.T(g.Lang, key) }

func (g GlobalRenderData) Tf(key string, args ...any) string {
	return locale.Tf(g.Lang, key, args...)
}

// RenderData is implemented by template data structs.
type RenderData interface {
	// GlobalData returns a pointer to the global render data.
	Global() *GlobalRenderData
}

// NewBaseRenderData initializes a new BaseRenderData.
func NewBaseRenderData(ctx *Context) *BaseRenderData {
	reader := ctx.Dates()
	lang := reader.Lang
	// Base is escaped, for the hrefs templates build by hand with it.
	global := GlobalRenderData{
		Path:           ctx.Server.PageSegments(ctx.Request().URL.EscapedPath()),
		Base:           ctx.Server.EscapedBase(),
		Title:          alborz.BrandName,
		URL:            withoutTour(ctx.Request().URL),
		FirstDayOfWeek: alborz.Reading{}.WeekStart(),
		Lang:           lang,
		Swap:           ctx.PartialFor("main"),

		Asset: ctx.Server.AssetURL,
	}

	_, global.Revision = alborz.Build()
	_, global.Shell = ctx.Server.shell()
	if s := ctx.lookupSession(); s != nil {
		global.SessionID = s.ID
		if lock := s.Lock(); len(lock.Passkeys) > 0 {
			global.LockSeconds = int(lock.Wait() / time.Second)
		}
	}
	// A person reads the brand in their own script; what a machine reads stays BrandName.
	global.Brand = locale.T(lang, "brand.name")
	global.ProjectURL = ctx.Server.projectURL
	// The URL's language is in force, though the request still carries the cookie it replaces.
	global.Language = ctx.language()
	if v, ok := queryLanguage(ctx); ok {
		global.Language = v
	}
	global.LanguageChoices = locale.Choices()
	global.Languages = []FilterRow{{Label: locale.T(lang, "settings.langauto"), Current: global.Language == ""}}
	for _, c := range global.LanguageChoices {
		global.Languages = append(global.Languages, FilterRow{Label: c.Name, Value: c.Code, Lang: c.Code, Current: c.Code == global.Language})
	}
	global.Primary, global.Secondary, global.Timezone = reader.Primary, reader.Secondary, reader.Loc
	if ctx.Login != nil {
		_, named := userZone(ctx)
		global.ZoneUnnamed = !named
	}
	global.Theme = ctx.Theme()
	global.ThemeAsset = ctx.theme().Asset
	global.ShellCSS = ctx.Server.shellCSS()
	global.PrintCSS, _ = ctx.Server.printCSS()
	global.AddonStyles = ctx.Server.addonStyles()
	global.TextSize = ctx.TextSize()
	global.Accent = ctx.Accent()
	global.Unified = ctx.Unified
	global.AlignByScript = ctx.alignByScript()
	global.HideAccountNames = ctx.Profile().Display.HideAccountNames
	swipes, _ := json.Marshal(ctx.Profile().Gestures.Resolved()) // Fixed string fields cannot fail to encode.
	global.Swipes = string(swipes)
	global.PhoneBar = !ctx.Profile().Display.PhoneBarOff
	global.CustomCSS = len(ctx.Server.loaded.Load().custom) > 0
	theme := ctx.theme()
	global.SchemePinned = theme.Scheme != ""
	global.ThemeColors = theme.Colors
	global.Scene = theme.Scene
	global.URLAccount = ctx.urlAccount
	global.From = ctx.From()
	// The query only: a body is the handler's to read, and a form keeps next in the address it posts to.
	if global.Back = localPath(ctx.QueryParam("next")); global.Back == "" {
		global.Back = global.From
	}
	global.Scope, global.Merged, global.Personal = ctx.urlAccount, ctx.Unified, ctx.personal
	// Values.Encode would escape the raw values again.
	req := global.URL
	kept := slices.DeleteFunc(strings.Split(req.RawQuery, "&"), func(p string) bool {
		return p == "" || strings.HasPrefix(p, "from=")
	})
	global.Own = req.EscapedPath()
	if q := strings.Join(kept, "&"); q != "" {
		global.Own += "?" + q
	}
	if u, err := url.Parse(global.From); err == nil && global.From != "" {
		global.Scope = u.Query().Get("account")
		global.Merged = global.Scope == "" && len(ctx.Logins()) > 1
	}
	// A notice belongs to the session, not to a login.
	global.Notice = ctx.popNotice()
	for _, l := range ctx.Logins() {
		if global.Notice == nil && l.Misread() {
			global.Notice = &Notice{Kind: NoticeWarning, Text: locale.T(lang, "notice.misread")}
		}
	}

	if ctx.Login != nil {
		global.LoggedIn = true
		global.Username = ctx.Login.Username()
		global.Accounts = ctx.Accounts()
		global.FirstDayOfWeek = ctx.Reading().WeekStart()
		global.StatusStart, global.StatusEnd = ctx.statusOn()
		global.StatusSeconds = int(statusEvery / time.Second)
		global.SearchViews = ViewRows(ctx, "", false, "")
		global.Scripts = ctx.scripts()
		global.Tour = ctx.tour(global.URL, global.Scope)
		global.TourStart = TourStart(global.URL)
	}

	return &BaseRenderData{GlobalData: global}
}

// Tf is T with a count and arguments, in the plural form the count calls for.
func (ctx *Context) Tf(key string, args ...any) string {
	return locale.Tf(requestLanguage(ctx), key, args...)
}

// T translates a namespaced string key into the request's UI language.
func (ctx *Context) T(key string) string {
	return locale.T(requestLanguage(ctx), key)
}

// PageLanguage is the UI language this request resolves to.
func (ctx *Context) PageLanguage() string {
	return requestLanguage(ctx)
}

// The URL's language outranks the cookie, so a page can be handed to a reader of another language;
// an empty one follows the browser.
func queryLanguage(ctx *Context) (string, bool) {
	q := ctx.Request().URL.Query()
	if v := q.Get("lang"); q.Has("lang") && (v == "" || locale.Supported(v)) {
		return v, true
	}
	return "", false
}

func requestLanguage(ctx *Context) string {
	if v, ok := queryLanguage(ctx); ok {
		return cmp.Or(v, locale.Match(ctx.Request().Header.Get("Accept-Language")))
	}
	if v := ctx.language(); v != "" {
		return v
	}
	return locale.Match(ctx.Request().Header.Get("Accept-Language"))
}

// renderInfo renders a full page carrying one explanatory sentence.
func renderInfo(ctx *Context, code int, message string) error {
	data := struct {
		BaseRenderData
		Message string
	}{*NewBaseRenderData(ctx), message}
	return ctx.Render(code, "info", &data)
}

// WithTitle sets the page's own title.
func (brd *BaseRenderData) WithTitle(title string) *BaseRenderData {
	brd.GlobalData.Title = title
	return brd
}

// Refused makes a form's refusal the page's notice (ADR 4); empty text leaves it as it was.
func (brd *BaseRenderData) Refused(text string) *BaseRenderData {
	if text != "" {
		brd.GlobalData.Notice = &Notice{Kind: NoticeFailed, Text: text}
	}
	return brd
}

// WithItem marks the page as showing one object.
func (brd *BaseRenderData) WithItem() *BaseRenderData {
	brd.GlobalData.Item = true
	return brd
}

// Dates is the request's reader: its language, calendars and, signed in, its zone.
func (ctx *Context) Dates() dates.Reader {
	r := dates.Reader{Lang: requestLanguage(ctx)}
	r.Primary, r.Secondary = ctx.calendars()
	// Unset means times keep their stored zones.
	if ctx.Login != nil {
		r.Loc = UserLocation(ctx)
	}
	return r
}

// DateField is the named field as the form sent it. A reader counting in two calendars is offered two
// inputs; a day typed into the second one is the day the field holds, asked for in that calendar.
func (ctx *Context) DateField(name string) dates.Field {
	field := dates.Field{
		Value:    strings.TrimSpace(ctx.FormValue(name)),
		Calendar: ctx.FormValue(name + fieldCalendar),
		Other:    ctx.FormValue(name + fieldSecondCalendar),
	}
	if second := strings.TrimSpace(ctx.FormValue(name + fieldSecond)); second != "" {
		field = dates.Field{Value: second, Calendar: field.Other, Other: field.Calendar}
	}
	return field
}

// The suffixes a date field's names take: the hidden calendar of each input, as templates/partials/form.html writes them.
const (
	fieldCalendar       = "-calendar"
	fieldSecond         = "-secondary"
	fieldSecondCalendar = "-secondary-calendar"
)

// PageTitle is the browser title: the page's subject and the brand, or the brand alone.
func (g *GlobalRenderData) PageTitle() string {
	brand := g.Brand
	if brand == "" {
		brand = alborz.BrandName
	}
	if g.Title == "" || g.Title == alborz.BrandName {
		return brand
	}
	return g.Title + " - " + brand
}

// renderer parses each page into its own clone of the layout and partials, so pages' blocks never collide.
type renderer struct {
	partials *template.Template
	pages    map[string]*template.Template
}

// sharedRenderer is a parsed template set with the result of checking its url
// calls against the route table it was built for.
type sharedRenderer struct {
	renderer *renderer
	urlErr   error
}

var rendererCache struct {
	sync.Mutex
	m map[string]*sharedRenderer
}

// cachedRenderer returns the parsed set for these template contents, static
// funcs and route names. Identical servers share it; it is immutable once built.
func cachedRenderer(files fs.FS, bundles []AddonBundle, keyFuncs, funcs template.FuncMap, names map[string]string) (*sharedRenderer, error) {
	key, err := templateCacheKey(files, bundles, keyFuncs, names)
	if err != nil {
		return nil, err
	}
	rendererCache.Lock()
	defer rendererCache.Unlock()
	if r := rendererCache.m[key]; r != nil {
		return r, nil
	}
	r, err := loadTemplates(files, funcs, bundles)
	if err != nil {
		return nil, err
	}
	shared := &sharedRenderer{renderer: r, urlErr: checkURLs(names, r)}
	if rendererCache.m == nil {
		rendererCache.m = map[string]*sharedRenderer{}
	}
	rendererCache.m[key] = shared
	return shared, nil
}

func templateCacheKey(files fs.FS, bundles []AddonBundle, funcs template.FuncMap, names map[string]string) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "funcs=%d\n", len(funcs))
	for _, name := range slices.Sorted(maps.Keys(funcs)) {
		// Names alone would share a renderer between servers whose
		// implementations differ under the same name.
		if v := reflect.ValueOf(funcs[name]); v.Kind() == reflect.Func {
			fmt.Fprintf(h, "func %s %x\n", name, v.Pointer())
		} else {
			fmt.Fprintf(h, "func %s %T\n", name, funcs[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		fmt.Fprintf(h, "route %s=%s\n", name, names[name])
	}
	sources := []struct {
		name string
		tree fs.FS
	}{{"", files}}
	for _, b := range bundles {
		sources = append(sources, struct {
			name string
			tree fs.FS
		}{"addons/" + b.Name + "/", b.Files})
	}
	for _, src := range sources {
		fmt.Fprintf(h, "source=%s\n", src.name)
		err := fs.WalkDir(src.tree, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(name, ".html") {
				return err
			}
			data, err := fs.ReadFile(src.tree, name)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "%s %d\n", name, len(data))
			h.Write(data)
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (r *renderer) Render(w io.Writer, name string, data any, ctx *Context) error {
	var renderData RenderData
	if data == nil {
		renderData = &struct{ BaseRenderData }{*NewBaseRenderData(ctx)}
	} else {
		var ok bool
		renderData, ok = data.(RenderData)
		if !ok {
			return fmt.Errorf("data passed to template %q doesn't implement RenderData", name)
		}
	}

	// A notice raised after the base data was built belongs to this page, not the next.
	if g := renderData.Global(); g.Notice == nil {
		g.Notice = ctx.popNotice()
	}

	start := time.Now()
	var err error
	if page, ok := r.pages[name]; ok {
		// A swap into main takes the page's own main block, not a second page inside the first (ADR 13).
		block := "layout"
		if renderData.Global().Swap {
			block = "swap"
		}
		err = page.ExecuteTemplate(w, block, data)
	} else {
		err = r.partials.ExecuteTemplate(w, name, data)
	}
	ctx.timing.Add("render", start, time.Now())
	return err
}

// loadTemplates reads layout.html and HTML partials into one set, and HTML pages into clones of it,
// named by its path without pages/ and .html.
func loadTemplates(files fs.FS, funcs template.FuncMap, bundles []AddonBundle) (*renderer, error) {
	partials := template.New("").Funcs(funcs)
	owner := map[string]string{}
	type source struct {
		files       fs.FS
		name, owner string
	}
	shared := []source{{files, "layout.html", "layout.html"}}
	collect := func(tree fs.FS, prefix string) error {
		if _, err := fs.Stat(tree, "partials"); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return fs.WalkDir(tree, "partials", func(name string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(name, ".html") {
				shared = append(shared, source{tree, name, prefix + name})
			}
			return err
		})
	}
	if err := collect(files, ""); err != nil {
		return nil, err
	}
	for _, bundle := range bundles {
		if err := collect(bundle.Files, "addons/"+bundle.Name+"/"); err != nil {
			return nil, err
		}
	}
	for _, file := range shared {
		parsed, defined, err := parseFile(file.files, file.name, funcs)
		if err != nil {
			return nil, err
		}
		// html/template lets a second definition replace the first without a word.
		for _, t := range defined {
			if first, ok := owner[t]; ok {
				old := partials.Lookup(t)
				if first != "layout.html" || old == nil || !parse.IsEmptyTree(old.Tree.Root) {
					return nil, fmt.Errorf("%s: %q is defined in %s already", file.owner, t, first)
				}
			}
			owner[t] = file.owner
		}
		if err := addTrees(partials, file.owner, parsed, file.name); err != nil {
			return nil, err
		}
	}

	pages := map[string]*template.Template{}
	addPages := func(tree fs.FS, prefix string) error {
		if _, err := fs.Stat(tree, "pages"); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return fs.WalkDir(tree, "pages", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(name, ".html") {
				return err
			}
			parsed, defined, err := parseFile(tree, name, funcs)
			if err != nil {
				return err
			}
			if !slices.Contains(defined, "main") && !slices.Contains(defined, "body") {
				return fmt.Errorf("%s: page must define main or body", name)
			}
			for _, forbidden := range []string{"layout", "base", "chrome", "bare", "nav", "status-bar"} {
				if slices.Contains(defined, forbidden) {
					return fmt.Errorf("%s: page cannot replace shared %q", name, forbidden)
				}
			}
			// A page fills the layout's blocks, or a partial's empty one; replacing a partial would change it for this page alone.
			for _, t := range defined {
				if s := partials.Lookup(t); s != nil && owner[t] != "layout.html" && !parse.IsEmptyTree(s.Tree.Root) {
					return fmt.Errorf("%s: %q is a partial in %s, not a block", name, t, owner[t])
				}
			}
			key := strings.TrimSuffix(strings.TrimPrefix(name, "pages/"), ".html")
			if _, exists := pages[key]; exists {
				return fmt.Errorf("%s%s: page %q is defined already", prefix, name, key)
			}
			page, err := partials.Clone()
			if err != nil {
				return err
			}
			if err := addTrees(page, prefix+name, parsed, name); err != nil {
				return err
			}
			pages[key] = page
			return resolved(page)
		})
	}
	if err := addPages(files, ""); err != nil {
		return nil, err
	}
	for _, bundle := range bundles {
		if err := addPages(bundle.Files, "addons/"+bundle.Name+"/"); err != nil {
			return nil, err
		}
	}
	return &renderer{partials: partials, pages: pages}, resolved(partials)
}

// resolved fails on a {{template}} naming nothing, which Go reports only when the call runs.
func resolved(set *template.Template) error {
	var tree *parse.Tree
	var walk func(parse.Node) error
	walk = func(n parse.Node) error {
		var branch *parse.BranchNode
		switch n := n.(type) {
		case *parse.ListNode:
			if n == nil {
				return nil
			}
			for _, c := range n.Nodes {
				if err := walk(c); err != nil {
					return err
				}
			}
		case *parse.IfNode:
			branch = &n.BranchNode
		case *parse.RangeNode:
			branch = &n.BranchNode
		case *parse.WithNode:
			branch = &n.BranchNode
		case *parse.TemplateNode:
			if set.Lookup(n.Name) == nil {
				at, _ := tree.ErrorContext(n)
				return fmt.Errorf("%s: no template %q", at, n.Name)
			}
		}
		if branch == nil {
			return nil
		}
		if err := walk(branch.List); err != nil {
			return err
		}
		return walk(branch.ElseList)
	}
	for _, t := range set.Templates() {
		if tree = t.Tree; tree != nil {
			if err := walk(tree.Root); err != nil {
				return err
			}
		}
	}
	return nil
}

// parseFile reads and parses a template file and the names it defines.
func parseFile(files fs.FS, name string, funcs template.FuncMap) (*template.Template, []string, error) {
	src, err := fs.ReadFile(files, name)
	if err != nil {
		return nil, nil, err
	}
	t, err := template.New(name).Funcs(funcs).Parse(string(src))
	if err != nil {
		return nil, nil, err
	}
	var defined []string
	for _, d := range t.Templates() {
		if d.Name() != name {
			defined = append(defined, d.Name())
		}
	}
	return t, defined, nil
}

// addTrees attaches the parsed file under rootName and its defined templates to dst,
// without parsing the source a second time.
func addTrees(dst *template.Template, rootName string, parsed *template.Template, srcName string) error {
	if root := parsed.Lookup(srcName); root != nil && root.Tree != nil {
		if _, err := dst.AddParseTree(rootName, root.Tree); err != nil {
			return err
		}
	}
	for _, d := range parsed.Templates() {
		if d.Name() == srcName || d.Tree == nil {
			continue
		}
		if _, err := dst.AddParseTree(d.Name(), d.Tree); err != nil {
			return err
		}
	}
	return nil
}

// Explained is one term and its meaning; a disclosure, since a phone has no hover.
type Explained struct {
	Term string
	Hint string
}

// RailRow is one place under an account in a section's rail.
type RailRow struct {
	Label  string
	Href   string
	Active bool
}

// templates are every template of every page, each once.
func (r *renderer) templates() []*template.Template {
	seen := map[*parse.Tree]bool{}
	var out []*template.Template
	for _, set := range append([]*template.Template{r.partials}, slices.Collect(maps.Values(r.pages))...) {
		for _, t := range set.Templates() {
			if t.Tree != nil && !seen[t.Tree] {
				seen[t.Tree] = true
				out = append(out, t)
			}
		}
	}
	return out
}
