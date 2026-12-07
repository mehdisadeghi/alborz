package web

import (
	"git.mehdix.org/alborz/pim/calendar"
	"git.mehdix.org/alborz/pim/dav"
	"git.mehdix.org/alborz/pim/store"
	pimweb "git.mehdix.org/alborz/pim/web"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-ical"
)

type plugin struct{ *calendar.Calendars }

// Mount serves calendars and tasks and returns the calendars it serves.
func Mount(g *web.Group, st *store.Store) (*calendar.Calendars, error) {
	srv := g.Server()
	c, err := calendar.New(srv.Server, st)
	if err != nil {
		return nil, err
	}
	p := &plugin{c}

	registerRoutes(p, g)
	for _, s := range []pimweb.TrashSection{
		{Name: "trash", Route: "calendar.trash", Path: "/calendar/trash", Section: "nav.calendar", Home: "calendar.month",
			Match: pimweb.TrashComponent(store.Calendar, ical.CompEvent), Rail: p.eventRail},
		{Name: "tasks.trash", Route: "calendar.tasks.trash", Path: "/tasks/trash", Section: "nav.tasks", Home: "calendar.tasks",
			Match: pimweb.TrashComponent(store.Calendar, ical.CompToDo), Rail: p.taskRail},
		{Name: "journal.trash", Route: "calendar.journal.trash", Path: "/journal/trash", Section: "nav.journal", Home: "calendar.journal",
			Match: pimweb.TrashComponent(store.Calendar, ical.CompJournal), Rail: p.journalRail},
	} {
		pimweb.RegisterTrash(g, p.DAV.Store, s)
	}
	srv.Searchers = append(srv.Searchers,
		web.Searcher{Kind: "events", Answers: []string{web.StarKey}, Rows: "events-found", Search: p.foundEvents},
		web.Searcher{Kind: "tasks", Answers: []string{web.StarKey}, Rows: "tasks-found", Search: p.foundTasks},
		web.Searcher{Kind: "journal", Answers: []string{web.StarKey}, Rows: "journal-found", Search: p.foundJournal})
	p.registerScheduling(g)
	web.Extend(srv, p.collectionPage().ShowOffer(p.DAV))
	srv.OnServers = append(srv.OnServers, pimweb.Cards(p.DAV, "settings.davcalendar", davAbilities))
	srv.OnAccountReady = append(srv.OnAccountReady, p.warm)
	srv.Status = append(srv.Status, web.Segment{Name: "calendar", Show: p.showToday})
	srv.Schedule.Add(srv.Options.ReminderTick, p.remind(srv))

	return c, nil
}

func davAbilities(found dav.Advertised) []web.Ability {
	return []web.Ability{
		{Label: "settings.davability3", Hint: "settings.davability3hint", Have: found.Has("3")},
		{Label: "settings.davabilityacl", Hint: "settings.davabilityaclhint", Have: found.Has("access-control")},
		{Label: "settings.davabilitysched", Hint: "settings.davabilityschedhint", Have: found.Has("calendar-auto-schedule")},
		{Label: "settings.davabilitymkcol", Hint: "settings.davabilitymkcolhint", Have: found.Has("extended-mkcol")},
	}
}
