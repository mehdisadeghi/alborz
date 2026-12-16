package web

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"git.mehdix.org/alborz"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// RemovePasskey removes one passkey from the session; false when none has that id.
func (s *Session) RemovePasskey(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, p := range s.lock.Passkeys {
		if p.ID() == id {
			s.lock.Passkeys = append(s.lock.Passkeys[:i:i], s.lock.Passkeys[i+1:]...)
			return true
		}
	}
	return false
}

// SetLockAfter changes how long the session waits before it locks.
func (s *Session) SetLockAfter(d time.Duration) {
	s.mu.Lock()
	s.lock.After = d
	s.mu.Unlock()
}

// Lock is the session's lock as it stands.
func (s *Session) Lock() alborz.Lock {
	s.mu.Lock()
	defer s.mu.Unlock()
	return alborz.Lock{Passkeys: append([]alborz.Passkey(nil), s.lock.Passkeys...), After: s.lock.After}
}

func (s *Session) locks() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lock.Passkeys) > 0
}

// Locked reports whether the session wants its passkey; a session rebuilt after a restart starts locked.
func (s *Session) Locked(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lock.Passkeys) == 0 {
		return false
	}
	if now.Sub(s.active) > s.lock.Wait() {
		s.locked = true
	}
	return s.locked
}

func (s *Session) act(now time.Time) {
	s.mu.Lock()
	s.active = now
	s.mu.Unlock()
}

// LockNow locks the session as if the lock time had run out.
func (s *Session) LockNow() {
	s.mu.Lock()
	s.locked = true
	s.mu.Unlock()
}

func (s *Session) unlock(now time.Time) {
	s.mu.Lock()
	s.locked, s.active = false, now
	s.mu.Unlock()
}

// Registering the first passkey counts as activity so it does not lock at once.
func (s *Session) addPasskey(p alborz.Passkey) {
	s.mu.Lock()
	s.lock.Passkeys, s.active = append(s.lock.Passkeys, p), time.Now()
	s.mu.Unlock()
}

func (s *Session) usedPasskey(credential webauthn.Credential, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.lock.Passkeys {
		if bytes.Equal(s.lock.Passkeys[i].Credential.ID, credential.ID) {
			s.lock.Passkeys[i].Credential = credential
			s.lock.Passkeys[i].LastUsed = now.UTC()
		}
	}
}

func redirectToUnlock(ctx *Context) error {
	if unasked(ctx) {
		return ctx.NoContent(http.StatusNoContent)
	}
	to := ctx.Path("auth.unlock")
	if ctx.Request().Method == http.MethodGet {
		to += "?next=" + QueryValue(ctx.Request().URL.RequestURI())
	}
	// Unlocking takes the window; followed by htmx, it would land inside the piece asked for.
	if ctx.Request().Header.Get("HX-Request") == "true" || ctx.Request().Header.Get("HX-History-Restore-Request") == "true" {
		return ctx.Relocate(to)
	}
	return ctx.Redirect(http.StatusSeeOther, to)
}

// The user handle is the session id, so a passkey opens only this browser's session.
type passkeyUser struct {
	id   string
	name string
	lock alborz.Lock
}

func (u passkeyUser) WebAuthnID() []byte          { return []byte(u.id) }
func (u passkeyUser) WebAuthnName() string        { return u.name }
func (u passkeyUser) WebAuthnDisplayName() string { return u.name }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential {
	out := make([]webauthn.Credential, len(u.lock.Passkeys))
	for i, p := range u.lock.Passkeys {
		out[i] = p.Credential
	}
	return out
}

func (ctx *Context) passkeys() (*webauthn.WebAuthn, passkeyUser, error) {
	s := ctx.Session()
	origin := ctx.Origin()
	u, err := url.Parse(origin)
	if err != nil {
		return nil, passkeyUser{}, err
	}
	w, err := webauthn.New(&webauthn.Config{
		RPDisplayName: alborz.BrandName,
		RPID:          u.Hostname(),
		RPOrigins:     []string{origin},
	})
	name := alborz.BrandName
	if accounts := ctx.Accounts(); len(accounts) > 0 {
		name = accounts[0].Username
	}
	return w, passkeyUser{id: s.ID, name: name, lock: s.Lock()}, err
}

// User verification is required: the authenticator is the whole lock.
var userVerified = protocol.VerificationRequired

// PasskeyBegin writes the common WebAuthn ceremony options response.
func PasskeyBegin[T any](ctx *Context, begin func() (*T, error)) error {
	options, err := begin()
	if err != nil {
		return err
	}
	return ctx.JSON(http.StatusOK, options)
}

// PasskeyFailure writes the common JSON response for a failed WebAuthn ceremony.
func PasskeyFailure(ctx *Context, status int, label, text string, err error) error {
	var failure *protocol.Error
	if errors.As(err, &failure) && failure.Details == "Error validating origin" {
		// Other WebAuthn diagnostics can contain challenges; log only the origin mismatch.
		ctx.Logger().Printf("%s: %v (%q)", label, err, failure.DevInfo)
	} else {
		ctx.Logger().Printf("%s: %v", label, err)
	}
	return ctx.JSONError(status, text)
}

// BeginPasskey starts registering a passkey.
func (ctx *Context) BeginPasskey() (*protocol.CredentialCreation, error) {
	w, user, err := ctx.passkeys()
	if err != nil {
		return nil, err
	}
	options, ceremony, err := w.BeginRegistration(user,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{UserVerification: userVerified}),
		webauthn.WithExclusions(webauthn.Credentials(user.WebAuthnCredentials()).CredentialDescriptors()))
	if err != nil {
		return nil, err
	}
	ctx.Session().setCeremony(ceremony)
	return options, nil
}

// FinishPasskey keeps the passkey the browser registered under the given name.
func (ctx *Context) FinishPasskey(name string) error {
	w, user, err := ctx.passkeys()
	if err != nil {
		return err
	}
	s := ctx.Session()
	ceremony := s.takeCeremony()
	if ceremony == nil {
		return protocol.ErrBadRequest.WithDetails("no registration was started")
	}
	credential, err := w.FinishRegistration(user, *ceremony, ctx.Request())
	if err != nil {
		return err
	}
	s.addPasskey(alborz.Passkey{Name: name, Added: time.Now().UTC(), Credential: *credential})
	return ctx.Server.Sessions.Save(s)
}

// BeginUnlock starts an assertion by one of the session's passkeys.
func (ctx *Context) BeginUnlock() (*protocol.CredentialAssertion, error) {
	w, user, err := ctx.passkeys()
	if err != nil {
		return nil, err
	}
	options, ceremony, err := w.BeginLogin(user, webauthn.WithUserVerification(userVerified))
	if err != nil {
		return nil, err
	}
	ctx.Session().setCeremony(ceremony)
	return options, nil
}

// FinishUnlock checks the assertion, opens the session and stores the moved counter.
func (ctx *Context) FinishUnlock() error {
	w, user, err := ctx.passkeys()
	if err != nil {
		return err
	}
	s := ctx.Session()
	ceremony := s.takeCeremony()
	if ceremony == nil {
		return protocol.ErrBadRequest.WithDetails("no unlock was started")
	}
	credential, err := w.FinishLogin(user, *ceremony, ctx.Request())
	if err != nil {
		return err
	}
	// The library only flags a counter that did not advance; refuse it here.
	if credential.Authenticator.CloneWarning {
		return fmt.Errorf("passkey %s: its counter did not advance, as a copied one's does not", base64.RawURLEncoding.EncodeToString(credential.ID))
	}
	now := time.Now()
	s.usedPasskey(*credential, now)
	s.unlock(now)
	if err := ctx.renewRemembered(now); err != nil {
		return err
	}
	return ctx.Server.Sessions.Save(s)
}

func (s *Session) setCeremony(c *webauthn.SessionData) {
	s.mu.Lock()
	s.ceremony = c
	s.mu.Unlock()
}

func (s *Session) takeCeremony() *webauthn.SessionData {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.ceremony
	s.ceremony = nil
	return c
}

// EndSession signs every account out and forgets what the browser asked to be remembered.
func (ctx *Context) EndSession() {
	session := ctx.lookupSession()
	if session == nil {
		return
	}
	live, _ := session.Accounts()
	for _, s := range live {
		if err := ctx.Server.Pushes.SignedOut(s.Username(), session.ID); err != nil {
			ctx.Logger().Printf("failed to end push subscription: %v", err)
		}
		ctx.Server.ForgetAccount(s.Username())
		session.remove(s.Username())
		s.Close()
	}
	for _, name := range session.rememberNames() {
		if err := ctx.Server.Pushes.SignedOut(name, session.ID); err != nil {
			ctx.Logger().Printf("failed to end push subscription: %v", err)
		}
	}
	if err := ctx.Server.Sessions.delete(session.ID); err != nil {
		ctx.Logger().Printf("failed to forget the session: %v", err)
	}
	ctx.SetCookie(ctx.cookie(sessionCookieName, "", 0))
	ctx.session, ctx.Login, ctx.defaultLogin = nil, nil, nil
}
