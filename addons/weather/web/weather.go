// Package web shows the weather at the reader's place as a segment of the status bar, and the
// page that chooses the place.
package web

import (
	"embed"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/addons/weather"
	"git.mehdix.org/alborz/web"
)

//go:embed pages partials assets
var pages embed.FS

// kmh is km/h in one m/s, the unit DWD gives wind in.
const kmh = 3.6

// celsius is 0 °C in kelvin, the unit DWD gives temperature in.
const celsius = 273.15

// Mount offers the weather at the start of the bar and the page that sets the place.
func Mount(g *web.Group, w *weather.Service) {
	g.Group("", "", web.Personal).GET("place", "/weather", func(ctx *web.Context) error { return handlePlace(ctx, w) })
	g.GET("calendar", "/weather/calendar", func(ctx *web.Context) error { return handleCalendar(ctx, w) })
	g.POST("place", "/weather", handleChoose)
	s := g.Server()
	if err := s.RegisterAddonBundle("weather", pages); err != nil {
		panic(err)
	}
	extendCalendar(s)
	s.Status = append(s.Status, web.Segment{Name: "weather", Page: "weather.place", Show: func(ctx *web.Context) (web.Shown, error) {
		return show(ctx, w), nil
	}})
}

// show never fails the bar: a source that did not answer is a dash until the next refresh.
func show(ctx *web.Context, w *weather.Service) web.Shown {
	link := ctx.URL("weather.place")
	place := ctx.Profile().Place
	if place.Name == "" {
		return web.Shown{Parts: []string{ctx.T("weather.choose")}, Link: link}
	}
	r, err := w.Now(place.Lat, place.Lon, time.Now())
	switch {
	case errors.Is(err, weather.ErrNoStation):
		return web.Shown{Parts: []string{ctx.T("weather.nostation")}, Link: link}
	case err != nil:
		ctx.Logger().Printf("weather: %v", err)
		return web.Shown{}
	}
	h := r.Hour
	temp := ctx.Tf("weather.celsius", int(math.Round(h.Kelvin-celsius)))
	title := []string{place.Name}
	if r.Condition.Key != "" {
		glyph := r.Condition.Night
		if r.Day {
			glyph = r.Condition.Day
		}
		temp = glyph + " " + temp
		title = append(title, ctx.T(r.Condition.Key))
	}
	if !math.IsNaN(h.Wind) {
		title = append(title, ctx.Tf("weather.wind", int(math.Round(h.Wind*kmh))))
	}
	if !math.IsNaN(h.Precip) {
		title = append(title, ctx.Tf("weather.precip", int(math.Round(h.Precip))))
	}
	title = append(title,
		ctx.Tf("weather.at", ctx.Dates().Clock(h.At)),
		// Isolated, as a title cannot hold a bdi: a Latin name ending in a dot would turn in a Persian line.
		ctx.T("weather.station")+" \u2068"+r.Station.Name+"\u2069 · "+ctx.Tf("weather.km", int(math.Round(r.Km))),
		ctx.T("weather.source"))
	return web.Shown{Parts: []string{temp}, Title: strings.Join(title, "\n"), Link: link}
}

// Choice is a place and the station its weather would come from.
type Choice struct {
	alborz.Place
	Station string
	Km      int
	// Far is a place with no station near enough.
	Far bool
	// Detail stands in for the station line where the station list did not answer.
	Detail string
}

// PlaceRenderData is the place in force and the places a search found.
type PlaceRenderData struct {
	web.BaseRenderData
	Rail     map[string][]web.RailRow
	Query    string
	Searched bool
	Found    []Choice
	Current  *Choice
	// FarKm is the distance past which a station is not offered.
	FarKm int
	// Forecast is the place's forecast panel; it stands with a message where the source did not answer.
	Forecast *ForecastRenderData
	// Places is the server a search asks and its usage policy; empty searches the stations.
	Places, Policy string
}

func handlePlace(ctx *web.Context, w *weather.Service) error {
	data := &PlaceRenderData{
		BaseRenderData: *web.NewBaseRenderData(ctx).WithTitle(ctx.T("weather.status")),
		Rail:           web.SettingsRail(ctx),
		Query:          strings.TrimSpace(ctx.QueryParam("query")),
		FarKm:          weather.MaxStationKm,
	}
	data.Places, data.Policy = w.Places()
	choice := func(p alborz.Place) (Choice, error) {
		st, km, err := w.Near(p.Lat, p.Lon)
		if err != nil && !errors.Is(err, weather.ErrNoStation) {
			return Choice{}, err
		}
		return Choice{Place: p, Station: st.Name, Km: int(math.Round(km)), Far: err != nil}, nil
	}
	refused := func(err error, key string) error {
		ctx.Logger().Printf("weather: %v", err)
		data.Refused(ctx.T(key))
		return ctx.Render(http.StatusOK, "weather/place", data)
	}
	if p := ctx.Profile().Place; p.Name != "" {
		c, err := choice(p)
		if err != nil {
			// The station list's own failure keeps the place shown, with the forecast's sentence beside it.
			c = Choice{Place: p, Detail: ctx.T("weather.unanswered")}
		}
		data.Current = &c
		data.Forecast = forecastOf(ctx, w, p)
	}
	if data.Query != "" {
		data.Searched = true
		found, err := w.Search(ctx.Request().Context(), data.Query, ctx.PageLanguage())
		if err != nil {
			return refused(err, "weather.searchfailed")
		}
		for _, p := range found {
			c, err := choice(p)
			if err != nil {
				return refused(err, "weather.unanswered")
			}
			data.Found = append(data.Found, c)
		}
	}
	return ctx.Render(http.StatusOK, "weather/place", data)
}

// ForecastRenderData is the place page's forecast panel: the next hours grouped by their day and
// today with six days as rows, or the one line that says what the source did not give.
type ForecastRenderData struct {
	HourGroups []HourGroup
	Days       []DayRow
	Message    string
}

// HourGroup is one calendar day's share of the next 24 hours.
type HourGroup struct {
	At    time.Time
	Label string
	Hours []HourRow
}

// DayRow is one day of the forecast as the page lists it; a figure the forecast does not hold is empty.
type DayRow struct {
	At        time.Time
	Label     string
	Glyph     string
	Condition string
	High, Low string
	Detail    string
	Title     string
}

// HourRow is one hour of the strip, its figures told in the reader's language; what the forecast
// does not hold is empty and the title carries in full.
type HourRow struct {
	At    time.Time
	Clock string
	Glyph string
	Temp  string
	Rain  string
	Title string
}

// forecastOf builds the place page's forecast panel from the one copy the service keeps: the next
// 24 hours as the strip, today with six days as rows. A source that did not answer leaves the
// panel standing with its sentence, never the page's own lists.
func forecastOf(ctx *web.Context, w *weather.Service, p alborz.Place) *ForecastRenderData {
	steps, err := w.Hours(p.Lat, p.Lon, time.Now(), 8*24)
	if err != nil || len(steps) == 0 {
		key := "weather.unanswered"
		switch {
		case errors.Is(err, weather.ErrNoStation):
			key = "weather.nostation"
		case err == nil || errors.Is(err, weather.ErrNoHour):
			key = "weather.noforecast"
		default:
			ctx.Logger().Printf("weather: %v", err)
		}
		return &ForecastRenderData{Message: ctx.T(key)}
	}
	dates := ctx.Dates()
	now := dates.In(time.Now())
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	isToday := func(at time.Time) bool { return at.Format(time.DateOnly) == today.Format(time.DateOnly) }
	label := func(at time.Time) string {
		switch {
		case isToday(at):
			return ctx.T("weather.today")
		case at.Format(time.DateOnly) == today.AddDate(0, 0, 1).Format(time.DateOnly):
			return ctx.T("weather.tomorrow")
		}
		return dates.ShortDay(at)
	}
	data := &ForecastRenderData{}
	// The strip: the next 24 hours, split wherever the local date changes.
	day := -1
	for _, s := range steps[:min(24, len(steps))] {
		at := dates.In(s.At)
		if day < 0 || data.HourGroups[day].At.Format(time.DateOnly) != at.Format(time.DateOnly) {
			data.HourGroups = append(data.HourGroups, HourGroup{At: at, Label: label(at)})
			day = len(data.HourGroups) - 1
		}
		data.HourGroups[day].Hours = append(data.HourGroups[day].Hours, hourRow(ctx, s))
	}
	// The rows: every day the copy holds, today first, at most seven of them.
	type held struct {
		at    time.Time
		steps []weather.Step
	}
	var days []held
	for _, s := range steps {
		at := dates.In(s.At)
		if len(days) == 0 || days[len(days)-1].at.Format(time.DateOnly) != at.Format(time.DateOnly) {
			days = append(days, held{at: at})
		}
		days[len(days)-1].steps = append(days[len(days)-1].steps, s)
	}
	if len(days) > 7 {
		days = days[:7]
	}
	for _, day := range days {
		data.Days = append(data.Days, dayRow(ctx, day.at, day.steps, isToday))
	}
	return data
}

// hourRow is one hour of the strip; its title tells in full what its cells tell in part.
func hourRow(ctx *web.Context, s weather.Step) HourRow {
	row := HourRow{At: s.At, Clock: ctx.Dates().Clock(s.At)}
	var title []string
	if s.Condition.Key != "" {
		row.Glyph = s.Condition.Night
		if s.Day {
			row.Glyph = s.Condition.Day
		}
		title = append(title, ctx.T(s.Condition.Key))
	}
	if !math.IsNaN(s.Kelvin) {
		row.Temp = ctx.Tf("weather.celsius", int(math.Round(s.Kelvin-celsius)))
		title = append(title, row.Temp)
	}
	if !math.IsNaN(s.Precip) {
		row.Rain = ctx.Tf("weather.percent", int(math.Round(s.Precip)))
		title = append(title, ctx.Tf("weather.precip", int(math.Round(s.Precip))))
	}
	if !math.IsNaN(s.Wind) {
		title = append(title, ctx.Tf("weather.wind", int(math.Round(s.Wind*kmh))))
	}
	if !math.IsNaN(s.Cover) {
		title = append(title, ctx.Tf("weather.cover", int(math.Round(s.Cover))))
	}
	title = append(title, row.Clock)
	row.Title = strings.Join(title, " · ")
	return row
}

// dayRow is one day of the rows: its representative hour's condition, the day's high and low from
// every hour the copy holds of it, and the day's strongest precipitation chance and wind.
func dayRow(ctx *web.Context, at time.Time, steps []weather.Step, isToday func(time.Time) bool) DayRow {
	row := DayRow{At: at, Label: ctx.Dates().ShortDay(at)}
	if isToday(at) {
		row.Label = ctx.T("weather.today")
	}
	// Today is told by the hour in progress; a future day by the step nearest its local noon.
	pick := steps[0]
	if !isToday(at) {
		noon := time.Date(at.Year(), at.Month(), at.Day(), 12, 0, 0, 0, at.Location())
		for _, s := range steps[1:] {
			if closer(s.At, pick.At, noon) {
				pick = s
			}
		}
	}
	var title []string
	if pick.Condition.Key != "" {
		row.Glyph = pick.Condition.Night
		if pick.Day {
			row.Glyph = pick.Condition.Day
		}
		row.Condition = ctx.T(pick.Condition.Key)
		title = append(title, row.Condition)
	}
	if !math.IsNaN(pick.Kelvin) {
		title = append(title, ctx.Tf("weather.celsius", int(math.Round(pick.Kelvin-celsius))))
	}
	high, low := math.Inf(-1), math.Inf(1)
	maxPrecip, maxWind := math.Inf(-1), math.Inf(-1)
	for _, s := range steps {
		if !math.IsNaN(s.Kelvin) {
			high, low = math.Max(high, s.Kelvin), math.Min(low, s.Kelvin)
		}
		if !math.IsNaN(s.Precip) {
			maxPrecip = math.Max(maxPrecip, s.Precip)
		}
		if !math.IsNaN(s.Wind) {
			maxWind = math.Max(maxWind, s.Wind)
		}
	}
	if !math.IsInf(high, -1) {
		row.High = ctx.Tf("weather.celsius", int(math.Round(high-celsius)))
		row.Low = ctx.Tf("weather.celsius", int(math.Round(low-celsius)))
	}
	var detail []string
	if !math.IsInf(maxPrecip, -1) {
		detail = append(detail, ctx.Tf("weather.precip", int(math.Round(maxPrecip))))
	}
	if !math.IsInf(maxWind, -1) {
		detail = append(detail, ctx.Tf("weather.maxwind", int(math.Round(maxWind*kmh))))
	}
	row.Detail = strings.Join(detail, " · ")
	if !math.IsNaN(pick.Cover) {
		title = append(title, ctx.Tf("weather.cover", int(math.Round(pick.Cover))))
	}
	title = append(title, detail...)
	row.Title = strings.Join(title, " · ")
	return row
}

// closer says whether at is nearer to noon than pick is.
func closer(at, pick, noon time.Time) bool {
	return at.Sub(noon)*at.Sub(noon) < pick.Sub(noon)*pick.Sub(noon)
}

// handleChoose keeps the place chosen, "lat,lon,name" as the row's button sends it; empty forgets it.
func handleChoose(ctx *web.Context) error {
	place := alborz.Place{}
	notice := "weather.forgotten"
	if sent := ctx.FormValue("place"); sent != "" {
		f := strings.SplitN(sent, ",", 3)
		if len(f) != 3 || strings.TrimSpace(f[2]) == "" {
			return web.NewError(http.StatusBadRequest, "no place named")
		}
		var err1, err2 error
		place.Name = strings.TrimSpace(f[2])
		place.Lat, err1 = strconv.ParseFloat(f[0], 64)
		place.Lon, err2 = strconv.ParseFloat(f[1], 64)
		if err1 != nil || err2 != nil || math.Abs(place.Lat) > 90 || math.Abs(place.Lon) > 180 {
			return web.NewError(http.StatusBadRequest, "no place at those coordinates")
		}
		notice = "weather.chosen"
	}
	if err := ctx.UpdateProfile(func(p *alborz.Profile) { p.Place = place }); err != nil {
		ctx.Notify(web.Notice{Kind: web.NoticeFailed, Text: ctx.SaveRefusal(err)})
	} else {
		ctx.PutNotice(ctx.T(notice))
	}
	return ctx.Redirect(http.StatusFound, ctx.Path("weather.place"))
}
