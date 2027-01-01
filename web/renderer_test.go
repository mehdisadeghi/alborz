package web

import (
	"testing"
	"testing/fstest"
	"time"
)

func TestDayRangeBoundsTheReadersDay(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	g := &GlobalRenderData{Timezone: loc}
	// 23:30 UTC is already the next day in Berlin.
	got := g.DayRange(time.Date(2026, 1, 31, 23, 30, 0, 0, time.UTC))
	if want := "after:2026-02-01 before:2026-02-02"; got != want {
		t.Fatalf("DayRange = %q, want %q", got, want)
	}
	if got := g.DayRange(time.Time{}); got != "" {
		t.Fatalf("DayRange of a zero time = %q, want empty", got)
	}
}

func TestTemplateLoaderIgnoresColocatedStyles(t *testing.T) {
	files := fstest.MapFS{
		"layout.html":          {Data: []byte(`{{define "layout"}}{{template "main" .}}{{end}}{{define "main"}}{{end}}`)},
		"partials/shared.html": {Data: []byte(`{{define "shared"}}Shared{{end}}`)},
		"partials/shared.css":  {Data: []byte(`{{ invalid template syntax`)},
		"pages/example.html":   {Data: []byte(`{{define "main"}}Example{{end}}`)},
		"pages/example.css":    {Data: []byte(`{{ invalid template syntax`)},
	}
	addon := fstest.MapFS{
		"partials/extra.html": {Data: []byte(`{{define "extra"}}Extra{{end}}`)},
		"partials/extra.css":  {Data: []byte(`{{ invalid template syntax`)},
		"pages/extra.html":    {Data: []byte(`{{define "main"}}Extra page{{end}}`)},
		"pages/extra.css":     {Data: []byte(`{{ invalid template syntax`)},
	}
	renderer, err := loadTemplates(files, nil, []AddonBundle{{Name: "example", Files: addon}})
	if err != nil {
		t.Fatal(err)
	}
	if len(renderer.pages) != 2 || renderer.pages["example"] == nil || renderer.pages["extra"] == nil {
		t.Fatalf("expected only the core and add-on HTML pages, got %v", renderer.pages)
	}
	if renderer.partials.Lookup("shared") == nil || renderer.partials.Lookup("extra") == nil {
		t.Fatal("core or add-on HTML partial was skipped")
	}
}
