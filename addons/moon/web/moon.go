// Package web shows the moon's phase as a segment of the status bar, and the page the segment opens.
package web

import (
	"embed"
	"fmt"
	"math"
	"net/http"
	"time"

	"git.mehdix.org/alborz/addons/moon"
	"git.mehdix.org/alborz/web"
)

//go:embed pages assets
var pages embed.FS

// Mount offers the phase at the end of the bar, beside the dates it belongs with, and its page.
func Mount(g *web.Group) {
	g.Group("", "", web.Personal).GET("status", "/moon", handleStatus)
	s := g.Server()
	if err := s.RegisterAddonBundle("moon", pages); err != nil {
		panic(err)
	}
	s.Status = append(s.Status, web.Segment{Name: "moon", End: true, Page: "moon.status", Show: func(ctx *web.Context) (web.Shown, error) {
		p, lit := moon.At(time.Now())
		name := ctx.T(fmt.Sprintf("moon.phase.%d", p))
		return web.Shown{
			Parts: []string{p.Emoji() + " " + name},
			Title: name + " · " + ctx.Tf("moon.lit", int(math.Round(lit*100))),
			Link:  ctx.URL("moon.status"),
		}, nil
	}})
}

// StatusData is the moon as the page lists it: the phase with the share of the disc it shows lit,
// the next new and full moons, and the coming fortnight as a strip of spots, each in the reader's zone.
type StatusData struct {
	web.BaseRenderData
	Rail              map[string][]web.RailRow
	Phase             moon.Phase
	Lit               int
	NextNew, NextFull time.Time
	Days              []Day
}

// Day is one spot of the strip: the phase at that day's noon, its name and lit share.
type Day struct {
	At    time.Time
	Glyph string
	Name  string
	Lit   int
}

func handleStatus(ctx *web.Context) error {
	now := time.Now()
	p, lit := moon.At(now)
	dates := ctx.Dates()
	days := make([]Day, 0, daysAhead)
	for i := range daysAhead {
		at := now.AddDate(0, 0, i)
		ph, share := moon.At(at)
		days = append(days, Day{
			At:    dates.In(at),
			Glyph: ph.Emoji(),
			Name:  ctx.T(fmt.Sprintf("moon.phase.%d", ph)),
			Lit:   int(math.Round(share * 100)),
		})
	}
	return ctx.Render(http.StatusOK, "moon/status", &StatusData{
		BaseRenderData: *web.NewBaseRenderData(ctx).WithTitle(ctx.T("moon.status")),
		Rail:           web.SettingsRail(ctx),
		Phase:          p,
		Lit:            int(math.Round(lit * 100)),
		NextNew:        dates.In(moon.NextNew(now)),
		NextFull:       dates.In(moon.NextFull(now)),
		Days:           days,
	})
}

// daysAhead is how many days the strip shows: half a synodic month, so it carries a new and a full moon.
const daysAhead = 15
