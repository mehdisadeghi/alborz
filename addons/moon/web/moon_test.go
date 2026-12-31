//go:build !nomoon && !noaddons

package web_test

import (
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"git.mehdix.org/alborz/addons/moon"
	. "git.mehdix.org/alborz/internal/alborztest"
)

// The bar's moon is the page's door: the segment links where it is turned on and asked for.
func TestTheMoonSegmentOpensItsPage(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithAddons())
	c := a.SignIn(t, User)
	if resp := c.Post(t, "settings.profile", url.Values{"status": {"moon"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("turning the moon on answered %s", resp.Status)
	}
	shown := c.Page(t, "core.status", "moon")
	if !strings.Contains(shown, `href="/moon`) {
		t.Errorf("the segment does not link the moon's page:\n%s", shown)
	}
}

// The page lists the moon's state: a strip of spots for the coming fortnight, the share of the
// disc lit as the bar tells it, and a date for each of the next new and full moons.
func TestTheMoonPage(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithAddons())
	c := a.SignIn(t, User)
	if resp := c.Post(t, "settings.profile", url.Values{"status": {"moon"}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("turning the moon on answered %s", resp.Status)
	}
	resp := c.Get(t, "moon.status")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the moon's page answered %s", resp.Status)
	}
	_, lit := moon.At(time.Now())
	if want := T(t, "moon.lit", int(math.Round(lit*100))); !strings.Contains(resp.Text, want) {
		t.Errorf("the page does not show the lit share %q:\n%s", want, resp.Text)
	}
	if got := strings.Count(resp.Text, `<time class="num"`); got != 2 {
		t.Errorf("the page holds %d dates, want 2:\n%s", got, resp.Text)
	}
	if got := strings.Count(resp.Text, `<li class="moon-spot"`); got != 15 {
		t.Errorf("the strip holds %d spots, want a fortnight:\n%s", got, resp.Text)
	}
}
