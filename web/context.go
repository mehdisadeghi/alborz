package web

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"

	"git.mehdix.org/alborz"
)

// Context is one request as a page sees it.
type Context struct {
	Server *Server

	request  *http.Request
	response *Response
	query    url.Values

	// quiet marks an action whose result shows in place, so it writes no notice.
	quiet         bool
	session       *Session
	sessionSecret string
	activity      bool // Set by Activity; streams and background requests leave it false.
	Login         *alborz.Login
	defaultLogin  *alborz.Login // the first listed account, for a page that needs one and was given none

	// Unified marks the merged all-accounts view; Login then anchors to one of its accounts.
	Unified bool

	// The accounts cookie only reflects the request, so account changes within one handler read their own writes here.
	accounts       []*alborz.Login
	accountsLoaded bool
	lostAccounts   []string

	timing *alborz.Timing

	urlAccount string
	// personal marks a page of the person, which no account scopes (Personal).
	personal bool

	// form is the multipart form read, whose files go with the request.
	form *Form
}

func (ctx *Context) Request() *http.Request { return ctx.request }

// SetRequest replaces the request, as one carrying a new context.
func (ctx *Context) SetRequest(r *http.Request) {
	ctx.request = r
	ctx.query = nil
}

func (ctx *Context) Response() *Response { return ctx.response }

// Logger is the server's logger.
func (ctx *Context) Logger() *log.Logger { return ctx.Server.Logger() }

// Errorf tells what failed here through the server's error logger.
func (ctx *Context) Errorf(format string, args ...any) { ctx.Server.Errorf(format, args...) }

// Param is the path value the route names, unescaped.
func (ctx *Context) Param(name string) string { return ctx.request.PathValue(name) }

func (ctx *Context) QueryParam(name string) string { return ctx.QueryParams().Get(name) }

func (ctx *Context) QueryParams() url.Values {
	if ctx.query == nil {
		ctx.query = ctx.request.URL.Query()
	}
	return ctx.query
}

// FormValue is as net/http's, a form that does not parse reading as empty.
func (ctx *Context) FormValue(name string) string {
	_ = ctx.parseForm()
	return ctx.request.FormValue(name)
}

// DecodeForm decodes a JSON form field into dst, preserving dst when the field is absent.
func DecodeForm[T any](ctx *Context, field string, dst *T, message string) (bool, error) {
	params, err := ctx.FormParams()
	if err != nil {
		return false, err
	}
	values, ok := params[field]
	if !ok || len(values) == 0 {
		return false, nil
	}
	if err := json.Unmarshal([]byte(values[0]), dst); err != nil {
		return true, NewError(http.StatusBadRequest, message)
	}
	return true, nil
}

// FormParams are the fields of a form, multipart or not, and the query.
func (ctx *Context) FormParams() (url.Values, error) {
	if err := ctx.parseForm(); err != nil {
		return nil, err
	}
	return ctx.request.Form, nil
}

func (ctx *Context) FormFile(name string) (*File, error) {
	if err := ctx.parseForm(); err != nil {
		return nil, err
	}
	if ctx.form == nil || len(ctx.form.File[name]) == 0 {
		return nil, http.ErrMissingFile
	}
	return ctx.form.File[name][0], nil
}

func (ctx *Context) MultipartForm() (*Form, error) {
	if err := ctx.parseForm(); err != nil {
		return nil, err
	}
	if ctx.form == nil {
		return nil, http.ErrNotMultipart
	}
	return ctx.form, nil
}

// parseForm reads the form once, a multipart one by ReadForm: net/http's own parse would spill its
// files unsealed to disk (ADR 65). The request then answers for its fields as if it had parsed them.
func (ctx *Context) parseForm() error {
	req := ctx.request
	if err := req.ParseForm(); err != nil || req.MultipartForm != nil ||
		!strings.HasPrefix(req.Header.Get("Content-Type"), "multipart/form-data") {
		return err
	}
	reader, err := req.MultipartReader()
	if err != nil {
		return err
	}
	form, err := ReadForm(reader)
	if err != nil {
		return err
	}
	ctx.form = form
	req.PostForm = form.Value
	for k, vs := range form.Value {
		req.Form[k] = append(req.Form[k], vs...)
	}
	req.MultipartForm = &multipart.Form{Value: form.Value}
	return nil
}

func (ctx *Context) Cookie(name string) (*http.Cookie, error) { return ctx.request.Cookie(name) }

func (ctx *Context) SetCookie(c *http.Cookie) { http.SetCookie(ctx.response, c) }

// Scheme is https behind TLS or a trusted proxy that says so, else http.
func (ctx *Context) Scheme() string {
	h := ctx.request.Header
	switch {
	case ctx.request.TLS != nil:
		return "https"
	case !ctx.viaTrustedProxy():
		return "http"
	case h.Get("X-Forwarded-Proto") != "":
		return h.Get("X-Forwarded-Proto")
	case h.Get("X-Forwarded-Protocol") != "":
		return h.Get("X-Forwarded-Protocol")
	case h.Get("X-Forwarded-Ssl") == "on":
		return "https"
	case h.Get("X-Url-Scheme") != "":
		return h.Get("X-Url-Scheme")
	}
	return "http"
}

// RealIP is the reader's address: the connection's, or the nearest one a trusted proxy names.
func (ctx *Context) RealIP() string {
	direct, _, _ := net.SplitHostPort(ctx.request.RemoteAddr)
	forwarded := ctx.request.Header.Values("X-Forwarded-For")
	if len(ctx.Server.trusted) == 0 || len(forwarded) == 0 {
		return direct
	}
	hops := append(strings.Split(strings.Join(forwarded, ","), ","), direct)
	for _, hop := range slices.Backward(hops) {
		ip, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(hop), "[]"))
		if err != nil {
			return direct
		}
		if !ctx.Server.trusts(ip) {
			return ip.Unmap().String()
		}
	}
	// Every hop is trusted, so the farthest is the best guess, normalized as the others are.
	farthest := strings.TrimSpace(hops[0])
	if ip, err := netip.ParseAddr(strings.Trim(farthest, "[]")); err == nil {
		return ip.Unmap().String()
	}
	return farthest
}

// ForwardedPrefix is the path a trusted proxy says alborz is served below, and whether it said one.
// A header from any other peer is ignored, as with the forwarded scheme and address.
func (ctx *Context) ForwardedPrefix() (string, bool) {
	if !ctx.viaTrustedProxy() {
		return "", false
	}
	value := strings.TrimSpace(ctx.request.Header.Get("X-Forwarded-Prefix"))
	if value == "" {
		return "", false
	}
	p := strings.TrimSuffix(value, "/")
	if p == "" || !strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.ContainsAny(p, " \t\r\n?#\\") {
		return "", false
	}
	return p, true
}

// viaTrustedProxy reports whether the connection comes from a proxy whose forwarded headers are believed.
func (ctx *Context) viaTrustedProxy() bool {
	peer, err := netip.ParseAddrPort(ctx.request.RemoteAddr)
	return err == nil && ctx.Server.trusts(peer.Addr())
}

// Redirect answers with code and the location, and no body.
func (ctx *Context) Redirect(code int, to string) error {
	if code < 300 || code > 308 {
		return NewError(http.StatusInternalServerError, "invalid redirect status")
	}
	ctx.response.Header().Set("Location", to)
	ctx.response.WriteHeader(code)
	return nil
}

// NoticeRedirect records a successful action and redirects to its result.
// FoundRedirect answers with the standard action redirect.
func (ctx *Context) FoundRedirect(to string) error { return ctx.Redirect(http.StatusFound, to) }

func (ctx *Context) NoticeRedirect(text, to string) error {
	ctx.PutNotice(text)
	return ctx.FoundRedirect(to)
}

// NotifyRedirect records a page notice and redirects to its result.
func (ctx *Context) NotifyRedirect(notice Notice, to string) error {
	ctx.Notify(notice)
	return ctx.FoundRedirect(to)
}

// SaveRedirect records a failed save or successful outcome and redirects to its result.
func (ctx *Context) SaveRedirect(err error, success, to string) error {
	if err != nil {
		return ctx.NotifyRedirect(Notice{Kind: NoticeFailed, Text: ctx.SaveRefusal(err)}, to)
	}
	return ctx.NoticeRedirect(success, to)
}

// SaveQuietRedirect records a failed save and otherwise returns quietly.
func (ctx *Context) SaveQuietRedirect(err error, to string) error {
	if err != nil {
		return ctx.NotifyRedirect(Notice{Kind: NoticeFailed, Text: ctx.SaveRefusal(err)}, to)
	}
	return ctx.QuietRedirect(to)
}

// QuietRedirect returns to the current workflow without adding a notice.
func (ctx *Context) QuietRedirect(to string) error {
	ctx.Quiet()
	return ctx.FoundRedirect(to)
}

// Render writes the named page or partial; nothing is written when it fails.
func (ctx *Context) Render(code int, name string, data any) error {
	var buf bytes.Buffer
	if err := ctx.Server.renderer().Render(&buf, name, data, ctx); err != nil {
		return err
	}
	// A piece names its shell as a page does, so an open page built on an older one loads whole instead (ADR 19).
	_, shell := ctx.Server.shell()
	ctx.response.Header().Set(shellHeader, shell)
	return ctx.Blob(code, "text/html; charset=UTF-8", buf.Bytes())
}

func (ctx *Context) JSON(code int, v any) error {
	ctx.contentType("application/json")
	ctx.response.WriteHeader(code)
	return json.NewEncoder(ctx.response).Encode(v)
}

// JSONError writes the standard error object used by script-facing endpoints.
func (ctx *Context) JSONError(code int, text string) error {
	return ctx.JSON(code, map[string]string{"error": text})
}

func (ctx *Context) NoContent(code int) error {
	ctx.response.WriteHeader(code)
	return nil
}

func (ctx *Context) Blob(code int, contentType string, b []byte) error {
	ctx.contentType(contentType)
	ctx.response.WriteHeader(code)
	_, err := ctx.response.Write(b)
	return err
}

func (ctx *Context) Stream(code int, contentType string, r io.Reader) error {
	ctx.contentType(contentType)
	ctx.response.WriteHeader(code)
	_, err := io.Copy(ctx.response, r)
	return err
}

// A type the handler set first stays.
func (ctx *Context) contentType(t string) {
	if h := ctx.response.Header(); h.Get("Content-Type") == "" {
		h.Set("Content-Type", t)
	}
}

// Response is the answer being written; Before runs its hooks as the header goes out.
type Response struct {
	http.ResponseWriter
	Status    int
	Committed bool
	before    []func()
}

// Before runs f just before the header is written.
func (r *Response) Before(f func()) { r.before = append(r.before, f) }

func (r *Response) WriteHeader(code int) {
	if r.Committed {
		return
	}
	for _, f := range r.before {
		f()
	}
	r.Status, r.Committed = code, true
	r.ResponseWriter.WriteHeader(code)
}

func (r *Response) Write(b []byte) (int, error) {
	if !r.Committed {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

func (r *Response) Flush() { http.NewResponseController(r.ResponseWriter).Flush() }

func (r *Response) Unwrap() http.ResponseWriter { return r.ResponseWriter }
