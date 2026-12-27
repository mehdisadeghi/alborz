package app

import (
	"log"
	"net/http"

	authweb "git.mehdix.org/alborz/auth/web"
	filtersweb "git.mehdix.org/alborz/filters/web"
	mailweb "git.mehdix.org/alborz/mail/web"
	calendarweb "git.mehdix.org/alborz/pim/calendar/web"
	contactsweb "git.mehdix.org/alborz/pim/contacts/web"
	pimweb "git.mehdix.org/alborz/pim/web"
	settingsweb "git.mehdix.org/alborz/settings/web"
	"git.mehdix.org/alborz/web"
)

// Options are the web's, and what the add-ons compiled in take.
type Options struct {
	web.Options
	// Addons holds the options of add-ons compiled into this binary.
	Addons map[string]any
	// NoAddons skips mounting add-ons (tests that do not exercise them).
	NoAddons bool
}

type addonRegistration func(*web.Group, Options) error

var addonRegistrations []addonRegistration

// Mount composes the groups, from out to in, and mounts each feature on its own.
func Mount(s *web.Server, options Options) error {
	// The pages sit below the base: the path of PublicURL, empty at the host's root.
	// DAV keeps its fixed address at the host root, where RFC 6764 discovery and
	// every emitted href find it (ADR 111).
	base := s.Base()
	// DAV clients send their password with every request and hold no session.
	dav := s.Group("", "dav", web.Secure)

	page := s.Group(base, "", web.Compress, web.SameOrigin, web.Secure, web.Prepare)
	public := page.Group("", "", web.Accounts, web.Noticed)
	// A locked session reaches only the way back in.
	unlock := page.Group("/unlock", "auth", web.Activity, web.SignedIn, web.Noticed)
	app := page.Group("", "", web.Activity, web.Lock, web.SignedIn, web.Noticed)
	// A stream is not compressed, which holds it back, nor the reader acting.
	events := s.Group(base, "", web.SameOrigin, web.Secure, web.Prepare, web.Lock, web.SignedIn)

	web.PublicRoutes(public)
	web.EventRoutes(events)
	authweb.Mount(public.Group("", "auth"), unlock, app.Group("", "auth"))
	mailboxes, err := mailweb.Mount(app.Group("", "mail"))
	if err != nil {
		return err
	}
	settingsweb.Mount(app.Group("", "settings"))
	st, err := pimweb.Mount(dav, app.Group("", "pim"))
	if err != nil {
		return err
	}
	// Calendar before contacts, so the servers page lists the collections on alborz last.
	calendars, err := calendarweb.Mount(app.Group("", "calendar"), st)
	if err != nil {
		return err
	}
	books, err := contactsweb.Mount(app.Group("", "contacts"), st)
	if err != nil {
		return err
	}
	// The dates the contacts name are a calendar.
	calendars.ContactDates = books.Dates
	// Mail from a contact is moved out of Junk (ADR 106).
	mailboxes.ContactAddresses = books.Addresses
	filtersweb.Mount(app.Group("/filters", "filters"))
	web.StatusRoutes(app)
	web.TourRoutes(app)
	web.SearchRoutes(app)
	if !options.NoAddons {
		for _, register := range addonRegistrations {
			if err := register(app, options); err != nil {
				return err
			}
		}
	}
	web.Fallback(app)
	if base != "" {
		// The host's root names the application below the base (ADR 111).
		s.Group("", "core", web.Secure).GET("root", "/{$}", func(ctx *web.Context) error {
			return ctx.FoundRedirect(base + "/")
		})
	}
	return nil
}

// New serves alborz with its features mounted.
func New(logger *log.Logger, options Options) (*web.Server, http.Handler, error) {
	s, err := web.New(logger, options.Options, mailweb.TemplateFuncs)
	if err != nil {
		return nil, nil, err
	}
	if err := Mount(s, options); err != nil {
		s.Close()
		return nil, nil, err
	}
	h, err := s.Handler()
	if err != nil {
		s.Close()
		return nil, nil, err
	}
	return s, h, nil
}
