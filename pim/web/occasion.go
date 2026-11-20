package web

import (
	"git.mehdix.org/alborz/pim/contacts"
	"git.mehdix.org/alborz/web"
)

// Occasion names a contact's date for the reader: what its property stands for, else the label its
// card gives it, else a date and no more.
func Occasion(ctx *web.Context, date contacts.Date) string {
	switch date.Occasion {
	case contacts.Birth:
		return ctx.T("contacts.birthday")
	case contacts.Anniversary:
		return ctx.T("contacts.anniversary")
	case contacts.Death:
		return ctx.T("contacts.deathdate")
	}
	if date.Label != "" {
		return date.Label
	}
	return ctx.T("sort.date")
}
