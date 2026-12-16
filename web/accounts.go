package web

import (
	"errors"
	"fmt"
	"html/template"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"git.mehdix.org/alborz"
)

// Account describes one signed-in account for the rail.
type Account struct {
	Username string
}

func (ctx *Context) accountLogins() []*alborz.Login {
	if ctx.accountsLoaded {
		return ctx.accounts
	}
	s := ctx.lookupSession()
	if s == nil {
		return nil
	}
	logins, lost := s.Accounts()
	ctx.lostAccounts = append(ctx.lostAccounts, lost...)
	ctx.accounts = logins
	ctx.accountsLoaded = true
	return logins
}

// byName gives accounts one order everywhere; sign-in order is history, not order.
func byName(logins []*alborz.Login) {
	slices.SortStableFunc(logins, func(a, b *alborz.Login) int {
		return strings.Compare(strings.ToLower(a.Username()), strings.ToLower(b.Username()))
	})
}

// Accounts lists the signed-in accounts in rail order.
func (ctx *Context) Accounts() []Account {
	logins := ctx.accountLogins()
	accounts := make([]Account, len(logins))
	for i, s := range logins {
		accounts[i] = Account{Username: s.Username()}
	}
	return accounts
}

// Logins lists the live logins of every signed-in account.
func (ctx *Context) Logins() []*alborz.Login {
	return ctx.accountLogins()
}

// AddAccount adds the account to this browser's session and makes it the request's own.
func (ctx *Context) AddAccount(s *alborz.Login) {
	ctx.Session().add(s)
	ctx.added(s)
}

// added makes an account just put in the session the request's own.
func (ctx *Context) added(s *alborz.Login) {
	ctx.accountsLoaded = false
	first := !slices.ContainsFunc(ctx.accountLogins(), func(l *alborz.Login) bool { return l.Username() != s.Username() })
	ctx.Login = s
	ctx.defaultLogin = s
	ctx.joinProfile(s, first)
	for _, ready := range ctx.Server.OnAccountReady {
		ready(ctx, s)
	}
}

var errSignInCrossed = errors.New("the password changed while signing in")

// SignIn signs the account in, adds it to this browser and keeps its password where asked. A sign-in
// begun before the account's other browsers were signed out is refused: the mail server may have let
// it in with the password since replaced (ADR 68).
func (ctx *Context) SignIn(username, password string, remember bool) error {
	began := time.Now()
	login, err := ctx.Server.SignIn(username, password, ctx.RealIP())
	if err != nil {
		return err
	}
	ss, session, account := ctx.Server.Sessions, ctx.Session(), login.Username()
	// Under the lock SignOutOthers stamps with, so it either refuses this login or finds it.
	ss.mu.Lock()
	crossed := !ss.signedOut[account].Before(began)
	if !crossed {
		session.add(login)
		if remember {
			err = ctx.SetLoginToken(account, password)
		}
	}
	ss.mu.Unlock()
	if crossed {
		login.Close()
		return errSignInCrossed
	}
	ctx.added(login)
	return err
}

// URLAccount returns the request's account parameter, "" when none.
func (ctx *Context) URLAccount() string {
	return ctx.urlAccount
}

// readable undoes escapes RFC 3986 does not require in a query.
var readable = strings.NewReplacer("%40", "@", "%2F", "/", "%3A", ":", "%3F", "?", "%2C", ",")

// QueryValue escapes v for a URL query, leaving readable what RFC 3986 allows.
func QueryValue(v string) string {
	return readable.Replace(url.QueryEscape(v))
}

// Query encodes q, keys in order, each value as QueryValue writes it.
func Query(q url.Values) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(q)) {
		for _, v := range q[k] {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(QueryValue(k))
			b.WriteByte('=')
			b.WriteString(QueryValue(v))
		}
	}
	return b.String()
}

// QueryPath appends encoded query values to a path, preserving an existing query.
func QueryPath(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + Query(q)
}

// AccountPath appends the request's account parameter to path.
func (ctx *Context) AccountPath(path string) string {
	return AccountURL(path, ctx.urlAccount)
}

// NextOr returns the local page the form asked to return to, or fallback.
func (ctx *Context) NextOr(fallback string) string {
	if next := localPath(ctx.FormValue("next")); next != "" {
		return next
	}
	return fallback
}

// From returns the list an object's page was opened from, or "".
func (ctx *Context) From() string {
	return localPath(ctx.QueryParam("from"))
}

func localPath(raw string) string {
	if raw == "" {
		return ""
	}
	// Browsers read a backslash as a slash, so "/\\host" leaves the site like "//host".
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") ||
		strings.HasPrefix(u.Path, "//") ||
		strings.ContainsRune(raw, '\\') {
		return ""
	}
	return u.String()
}

// LoginFor returns the live login of the account the address names, or nil.
func (ctx *Context) LoginFor(username string) *alborz.Login {
	username = alborz.AccountName(username)
	for _, s := range ctx.accountLogins() {
		if s.Username() == username {
			return s
		}
	}
	return nil
}

// LogoutAccount signs out the named account and returns the next remaining one, or nil.
func (ctx *Context) LogoutAccount(username string) *alborz.Login {
	s := ctx.lookupSession()
	if s == nil {
		return nil
	}
	target := s.remove(username)
	if target == nil {
		return ctx.defaultLogin
	}
	target.Close()
	// Signing out ends the browser's notifications; a failure leaves them to be turned off by hand.
	if err := ctx.Server.Pushes.SignedOut(username, s.ID); err != nil {
		ctx.Logger().Printf("sign out %s: %v", username, err)
	}
	ctx.accountsLoaded = false
	ctx.forgetLoginToken(target.Username())
	remaining, _ := s.Accounts()
	if len(remaining) == 0 {
		ctx.Login = nil
		ctx.defaultLogin = nil
		return nil
	}
	ctx.defaultLogin = remaining[0]
	ctx.Login = ctx.defaultLogin
	return ctx.defaultLogin
}

// SetLoginToken keeps the account's password sealed under the browser's secret.
func (ctx *Context) SetLoginToken(username, password string) error {
	ctx.Session()
	sealed, err := ctx.seal(password)
	if err != nil {
		return fmt.Errorf("keeping %q signed in: %w", username, err)
	}
	return ctx.saveRemembered(time.Now(), username, sealed)
}

func (ctx *Context) forgetLoginToken(username string) {
	s := ctx.lookupSession()
	if s == nil {
		return
	}
	s.forget(username)
	var err error
	if live, _ := s.Accounts(); len(live) == 0 && !s.remembered() {
		err = ctx.Server.Sessions.delete(s.ID)
	} else {
		err = ctx.Server.Sessions.Save(s)
	}
	if err != nil {
		ctx.Logger().Printf("failed to write the session: %v", err)
	}
}

// SignInRefusal returns the reader's message and status for a failed sign-in;
// an empty message means alborz itself failed.
func (ctx *Context) SignInRefusal(err error) (string, int) {
	if errors.Is(err, errSignInCrossed) {
		return ctx.T("notice.loginfailed"), http.StatusUnauthorized
	}
	if paused, ok := errors.AsType[alborz.PausedError](err); ok {
		minutes := int(math.Ceil(time.Until(paused.Until).Minutes()))
		return ctx.Tf("notice.loginpaused", minutes), http.StatusTooManyRequests
	}
	if _, ok := errors.AsType[alborz.AuthError](err); ok {
		return ctx.T("notice.loginfailed"), http.StatusUnauthorized
	}
	if domain, ok := errors.AsType[alborz.UnknownDomainError](err); ok {
		if domain.Domain == "" {
			return ctx.T("login.needsdomain"), http.StatusUnauthorized
		}
		return fmt.Sprintf(ctx.T("login.baddomain"), domain.Domain), http.StatusUnauthorized
	}
	if baseline, ok := errors.AsType[alborz.BaselineError](err); ok {
		return fmt.Sprintf(ctx.T("notice.loginerror"), baseline.Error()), http.StatusBadGateway
	}
	if upstream, ok := errors.AsType[alborz.UpstreamError](err); ok {
		if upstream.After == 0 {
			return ctx.Unanswered(upstream), http.StatusServiceUnavailable
		}
		return ctx.Unanswered(upstream), http.StatusGatewayTimeout
	}
	return "", http.StatusInternalServerError
}

// RestoreRememberedAccounts signs the session's remembered accounts back in
// and reports whether any came back.
func (ctx *Context) RestoreRememberedAccounts() bool {
	session := ctx.lookupSession()
	if session == nil {
		return false
	}
	type credential struct {
		address, password string
		sealed            []byte
	}
	var want []credential
	session.mu.Lock()
	for address, sealed := range session.remember {
		// A live account needs no second upstream sign-in.
		if session.liveLocked(address) {
			continue
		}
		password, ok := ctx.openRemembered(sealed, session.expires, time.Now())
		if !ok {
			continue
		}
		want = append(want, credential{address, password, slices.Clone(sealed)})
	}
	session.mu.Unlock()

	// Concurrent, so one unreachable upstream does not delay the others.
	logins := make([]*alborz.Login, len(want))
	refused := make([]error, len(want))
	var wg sync.WaitGroup
	for i, c := range want {
		wg.Go(func() {
			s, err := ctx.Server.Restore(c.address, c.password, ctx.RealIP())
			if err != nil {
				ctx.Logger().Printf("Login failed for %q from %s: %v", c.address, ctx.RealIP(), err)
				refused[i] = err
				return
			}
			logins[i] = s
		})
	}
	wg.Wait()

	var lost, marked []string
	forgot := false
	for i, err := range refused {
		if err == nil {
			continue
		}
		// A refused password is not retried: each retry is a failed login a server may ban.
		if errors.As(err, new(alborz.AuthError)) {
			if !session.forgetRefused(want[i].address, want[i].sealed) {
				continue
			}
			forgot = true
		}
		why, _ := ctx.SignInRefusal(err)
		if why == "" {
			why = err.Error()
		}
		say := ctx.T("notice.restorefailed")
		lost = append(lost, fmt.Sprintf(say, want[i].address, why))
		marked = append(marked, fmt.Sprintf(say,
			`<bdi class="ltr">`+template.HTMLEscapeString(want[i].address)+`</bdi>`,
			`<bdi>`+template.HTMLEscapeString(why)+`</bdi>`))
	}
	if forgot {
		if err := ctx.Server.Sessions.Save(session); err != nil {
			ctx.Logger().Printf("failed to write the session: %v", err)
		}
	}
	if len(lost) > 0 {
		session.notify(Notice{
			Kind:   NoticeFailed,
			Text:   strings.Join(lost, " · "),
			Markup: template.HTML(strings.Join(marked, " · ")),
		})
	}

	for i, s := range logins {
		if s == nil {
			continue
		}
		if !session.restored(s, want[i].address, want[i].sealed) {
			s.Close()
			continue
		}
		ctx.accountsLoaded = false
		ctx.Login = s
		ctx.defaultLogin = s
		for _, ready := range ctx.Server.OnAccountReady {
			ready(ctx, s)
		}
	}
	// A concurrent restore may have won; its live accounts serve this request too.
	live, _ := session.Accounts()
	if len(live) == 0 {
		return false
	}
	ctx.accountsLoaded = false
	ctx.Login, ctx.defaultLogin = live[0], live[0]
	return true
}

// InScope lists the accounts the page is about: every one on a merged page, else the one the URL names.
func (ctx *Context) InScope() []*alborz.Login {
	if ctx.Unified {
		return ctx.Logins()
	}
	return []*alborz.Login{ctx.Login}
}

// Scoped serves h per account: a settings form is one account's, so a unified GET redirects to name its account.
func Scoped(h HandlerFunc) HandlerFunc {
	return func(ctx *Context) error {
		if ctx.Unified && ctx.Request().Method == http.MethodGet {
			return ctx.FoundRedirect(AccountURL(ctx.Request().URL.RequestURI(), ctx.Login.Username()))
		}
		return h(ctx)
	}
}

// Personal serves a page of the person, which every account shares (the profile, the browser's passkeys):
// it is in no account's scope and in no merged one.
func Personal(h HandlerFunc) HandlerFunc {
	return func(ctx *Context) error {
		ctx.Unified, ctx.urlAccount, ctx.personal = false, "", true
		return h(ctx)
	}
}

// AccountQuery is the query naming an account, empty for none.
func AccountQuery(address string) string {
	return string(AccountParam("?", address))
}

// AccountURL appends an explicit account to a route, preserving existing query values.
func AccountURL(path, address string) string {
	if address == "" {
		return path
	}
	return QueryPath(path, url.Values{"account": {address}})
}
