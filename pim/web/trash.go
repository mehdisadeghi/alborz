package web

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/pim/dav"
	"git.mehdix.org/alborz/pim/store"
	"git.mehdix.org/alborz/web"
)

// TrashRenderData renders pim/trash.html: what the section deleted, and when the window ends.
type TrashRenderData struct {
	web.PageData[Rail]
	// Section is the section's name and Home its list, which the crumb leads back to.
	Section, Home string
	// Restore, Drop and Empty are the section's routes.
	Restore, Drop, Empty string
	Entries              []store.TrashEntry
	Hint                 string
	// Back is the page the toolbar's forms post back to, as a list action's next.
	Back string
}

// TrashSection is one section's trash: the page it shows on, and which entries it shows.
type TrashSection struct {
	// Name is the route's name in its group, Route the name the section links it by.
	Name, Route, Path string
	Section, Home     string
	Match             func(store.TrashEntry) bool
	Rail              func(*web.Context) (Rail, error)
}

// TrashComponent matches the entries of kind whose first iCalendar component is comp.
func TrashComponent(kind store.Kind, comp string) func(store.TrashEntry) bool {
	return func(e store.TrashEntry) bool {
		if e.Kind != kind {
			return false
		}
		if comp == "" {
			return true
		}
		return len(e.Components) > 0 && e.Components[0] == comp
	}
}

// RegisterTrash serves a section's trash: what it deleted, put back one entry, dropped one, or all of them.
func RegisterTrash(g *web.Group, st *store.Store, s TrashSection) {
	back := func(ctx *web.Context) string { return ctx.NextOr(ctx.Path(s.Route)) }
	g.GET(s.Name, s.Path, func(ctx *web.Context) error {
		rail, err := s.Rail(ctx)
		if err != nil {
			return err
		}
		// The section's views stay beside the trash, as they are on its list.
		rail.Views = map[string]any{"path": ctx.Path(s.Home), "view": "", "account": ctx.URLAccount()}
		data := &TrashRenderData{
			PageData: *web.NewPageData(ctx, ctx.T("aside.trash"), rail),
			Section:  ctx.T(s.Section), Home: ctx.Path(s.Home),
			Restore: s.Route + ".restore", Drop: s.Route + ".drop", Empty: s.Route + ".empty",
			Back: ctx.Request().URL.RequestURI(),
		}
		for _, login := range ctx.InScope() {
			entries, err := st.Trash(login.Username())
			if err != nil {
				return err
			}
			for _, e := range entries {
				if s.Match(e) {
					data.Entries = append(data.Entries, e)
				}
			}
		}
		slices.SortFunc(data.Entries, func(a, b store.TrashEntry) int { return b.DeletedAt.Compare(a.DeletedAt) })
		if !slices.ContainsFunc(rail.Items, func(c dav.Collection) bool { return c.Here }) {
			// Nothing of this section is kept here, so no delete of it can be put back: say so instead of
			// offering a trash that never fills.
			data.Hint = ctx.T("pim.trash.elsewhere")
		}
		return ctx.Render(http.StatusOK, "pim/trash", data)
	})
	g.POST(s.Name+".restore", s.Path+"/restore", func(ctx *web.Context) error {
		// The entry is written back as its owner, who the form names: the session's first login is not
		// the one the page is in, and cannot write in a collection it does not own.
		login := ctx.LoginFor(ctx.FormValue("account"))
		if login == nil {
			return alborz.NotFound("notfound.trash")
		}
		_, err := st.RestoreFromTrash(login.Username(), ctx.FormValue("id"), login.Username(), time.Now().UTC())
		switch {
		case errors.Is(err, store.ErrNoCollection):
			return ctx.SaveRedirect(errors.New(ctx.T("pim.trash.held")), ctx.T("notice.restored"), back(ctx))
		case errors.Is(err, store.ErrUIDConflict):
			return ctx.SaveRedirect(errors.New(ctx.T("pim.trash.taken")), ctx.T("notice.restored"), back(ctx))
		}
		return ctx.SaveRedirect(err, ctx.T("notice.restored"), back(ctx))
	})
	g.POST(s.Name+".drop", s.Path+"/drop", func(ctx *web.Context) error {
		owner := ctx.FormValue("account")
		if ctx.LoginFor(owner) == nil {
			return alborz.NotFound("notfound.trash")
		}
		if err := st.DeleteFromTrash(owner, ctx.FormValue("id")); err != nil {
			return err
		}
		return ctx.NoticeRedirect(ctx.T("notice.trashdropped"), back(ctx))
	})
	g.POST(s.Name+".empty", s.Path+"/empty", func(ctx *web.Context) error {
		logins := ctx.InScope()
		if owner := ctx.FormValue("account"); owner != "" {
			login := ctx.LoginFor(owner)
			if login == nil {
				return alborz.NotFound("notfound.trash")
			}
			logins = []*alborz.Login{login}
		}
		gone := 0
		for _, login := range logins {
			entries, err := st.Trash(login.Username())
			if err != nil {
				return err
			}
			for _, e := range entries {
				if s.Match(e) {
					if err := st.DeleteFromTrash(login.Username(), e.ID); err != nil && !errors.Is(err, store.ErrTrashGone) {
						return err
					}
					gone++
				}
			}
		}
		// A count of what went, so the notice states an action rather than the page's state.
		return ctx.NoticeRedirect(ctx.Tf("pim.trash.dropped", gone), back(ctx))
	})
}
