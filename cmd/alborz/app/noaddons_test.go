//go:build noaddons

package app_test

import (
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
	"git.mehdix.org/alborz/internal/locale"
)

func TestCoreBuildOmitsAddonFeatures(t *testing.T) {
	t.Parallel()
	a := Alborz(t)
	if len(a.Server.Addons) != 0 {
		t.Fatalf("core build offers %d add-ons", len(a.Server.Addons))
	}
	for _, segment := range a.Server.Status {
		if segment.Name == "moon" || segment.Name == "motd" || segment.Name == "weather" {
			t.Errorf("core build offers %s", segment.Name)
		}
	}
	for _, route := range a.Server.Routes() {
		for _, prefix := range []string{"moon.", "motd.", "season.", "weather."} {
			if strings.HasPrefix(route.Name, prefix) {
				t.Errorf("core build mounted %s", route.Name)
			}
		}
	}
	// No book of brands: its strings are not registered, so a borrowed name is no warning sign.
	if got := locale.T("en", "brands.elsewhere"); got != "brands.elsewhere" {
		t.Errorf("core build registers the brands book: %q", got)
	}
	for _, theme := range a.Server.Themes() {
		for _, seasonal := range []string{"spring", "summer", "autumn", "winter"} {
			if theme.Name == seasonal {
				t.Errorf("core build offers %s theme", seasonal)
			}
		}
	}
}
