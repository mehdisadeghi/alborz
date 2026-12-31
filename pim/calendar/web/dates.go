package web

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"time"

	"git.mehdix.org/alborz/pim"
	"git.mehdix.org/alborz/pim/calendar"
	"git.mehdix.org/alborz/pim/contacts"
	"git.mehdix.org/alborz/pim/dav"
	pimweb "git.mehdix.org/alborz/pim/web"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-webdav/caldav"
)

// contactDatesBudget bounds a month page's wait on one account's contacts' dates; a slow
// CardDAV server costs the dates alone, never the page.
const contactDatesBudget = 2 * time.Second

// pooledEvents is pooledCalendars with, after the calendars of each account whose contacts name a
// date, the calendar of those dates (calendar.DatesCalendar), and beside them the dates by account.
func (p *plugin) pooledEvents(ctx *web.Context) ([]pim.Account[*caldav.Client], map[string][]contacts.Dated, error) {
	accounts, err := p.pooledCalendars(ctx)
	if err != nil || p.ContactDates == nil {
		return accounts, nil, err
	}
	dated := map[string][]contacts.Dated{}
	for i, r := range dav.Across(ctx.Request().Context(), accounts, func(acc pim.Account[*caldav.Client]) string { return acc.Name },
		func(rc context.Context, acc pim.Account[*caldav.Client]) ([]contacts.Dated, error) {
			rc, cancel := context.WithTimeout(rc, contactDatesBudget)
			defer cancel()
			return p.ContactDates(rc, acc.Login)
		}) {
		// The address books' troubles are told on their own pages; here they cost the dates alone.
		if r.Err != nil {
			ctx.Logger().Printf("caldav: contacts' dates of %s: %v", r.Site.Name, r.Err)
		}
		if len(r.Value) > 0 {
			dated[r.Site.Name] = r.Value
			accounts[i].Collections = append(slices.Clip(accounts[i].Collections), calendar.DatesCalendar(r.Site.Name, ctx.T("calendar.contactdates")))
		}
	}
	return accounts, dated, nil
}

// contactDates draws, of the sites, the calendars of contacts' dates between start and end.
func contactDates(ctx *web.Context, sites []pim.Site[*caldav.Client], dated map[string][]contacts.Dated, start, end time.Time) []calendar.Occurrence {
	// The mark leads the title, so a narrow month cell clips the name and not what the day is.
	// A labelled date carries no mark: the label can name anything, and guessing its tone is not alborz's.
	mark := map[string]string{contacts.Birth: "🎂 ", contacts.Anniversary: "\U0001F942 ", contacts.Death: "\U0001F56F\uFE0F "}
	// No age is counted: a card often names the day and not the year, and a number read off a
	// guessed year would name the person wrongly. The year the card names stands beside the name;
	// the mark says what the day is, so the occasion needs no words of its own.
	// The year stands beside the name as a year is written: its language's digits, no separators.
	num := web.GlobalRenderData{Lang: ctx.PageLanguage()}.FormatYear
	title := func(name string, date contacts.Date, _ int) string {
		year := ""
		if date.Year > 0 {
			year = " (" + num(date.Year) + ")"
		}
		if mark[date.Occasion] == "" {
			return ctx.Tf("calendar.contactdate", name, pimweb.Occasion(ctx, date)) + year
		}
		return mark[date.Occasion] + name + year
	}
	var out []calendar.Occurrence
	for _, site := range sites {
		if calendar.IsDates(site.Collection.Path) {
			out = append(out, calendar.DateOccurrences(site.Collection, dated[site.Collection.Account], title, web.UserLocation(ctx), start, end)...)
		}
	}
	return out
}

// DatesRenderData renders dates.html, the page of an account's calendar of contacts' dates.
type DatesRenderData struct {
	web.PageData[pimweb.Rail]
	Name, Color, ListHref string
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// datesOr answers for the calendar of contacts' dates, whose page holds its colour, and leaves every
// other collection to its own page.
func (p *plugin) datesOr(collection func(*web.Context) error) func(*web.Context) error {
	return func(ctx *web.Context) error {
		path := dav.CanonicalCollectionPath(ctx.Param("path"))
		if !calendar.IsDates(path) {
			return collection(ctx)
		}
		rail, err := p.eventRail(ctx)
		if err != nil {
			return err
		}
		at := dav.At(rail.Items, path)
		if at == nil || at.Account != ctx.Login.Username() {
			return web.NewError(http.StatusNotFound, "no such calendar")
		}
		if ctx.Request().Method == http.MethodPost {
			color := ctx.FormValue("color")
			if !hexColor.MatchString(color) {
				return web.NewError(http.StatusBadRequest, "invalid colour")
			}
			if err := calendar.SetDatesColor(ctx.Request().Context(), ctx.Login, color); err != nil {
				return ctx.NotifyRedirect(pimweb.Refused(ctx, err), ctx.Request().URL.RequestURI())
			}
			// The page is what was edited.
			return ctx.QuietRedirect(ctx.Request().URL.RequestURI())
		}
		// The rail marks the calendar the page is of.
		at.Only = true
		return ctx.Render(http.StatusOK, "calendar/dates", &DatesRenderData{
			PageData: *web.NewPageData(ctx, at.Name, rail),
			Name:     at.Name, Color: at.Color, ListHref: ctx.Path("calendar.month"),
		})
	}
}
