package web_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// htmxPOST sends the rail form as the browser does, following every answer into main.
func htmxPOST(t *testing.T, a *App, c *Client, path string, form url.Values) *Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, a.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "main")
	resp := c.Do(t, req)
	for range 5 {
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return resp
		}
		req, err := http.NewRequest(http.MethodGet, a.URL+resp.Header.Get("Location"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Boosted", "true")
		req.Header.Set("HX-Target", "main")
		resp = c.Do(t, req)
	}
	return resp
}

// railForm is the edit page's rail form: where it posts, what it names next, and its ticks.
func railForm(t *testing.T, page string) (path string, form url.Values) {
	t.Helper()
	formHTML := Between(page, `<form id="rail-`, `</form>`)
	if formHTML == "" {
		t.Fatal("the page has no rail form")
	}
	action := regexp.MustCompile(`hx-post="([^"]+)"`).FindStringSubmatch(formHTML)
	hidden := regexp.MustCompile(`name="next" value="([^"]*)"`).FindStringSubmatch(formHTML)
	if action == nil || hidden == nil {
		t.Fatalf("the rail form posts %v with next %v", action, hidden)
	}
	form = url.Values{}
	form.Set("next", strings.ReplaceAll(hidden[1], "&amp;", "&"))
	return strings.ReplaceAll(action[1], "&amp;", "&"), form
}

// railTicks adds the ticks of page's rail form to form, leaving out the one path names.
func railTicks(t *testing.T, form url.Values, page, without string) {
	t.Helper()
	ticks := regexp.MustCompile(`name="cal" value="([^"]*)"( checked)?`).FindAllStringSubmatch(
		Between(page, `<form id="rail-`, `</form>`), -1)
	for _, tick := range ticks {
		form.Add("shown", tick[1])
		if tick[2] != "" && !strings.Contains(tick[1], without) {
			form.Add("cal", tick[1])
		}
	}
}

// Ticking another collection's checkbox on a calendar's edit page keeps the page: the form
// posts to the section's list and lands back on the edit page, not on a page that is not there.
func TestTickingAnotherCollectionsCheckboxOnTheEditPageKeepsThePage(t *testing.T) {
	t.Parallel()
	a, c := SignedIn(t, User)
	personal, _, work := mixed(t, c)

	page := c.Page(t, "calendar.collection", work, url.Values{"account": {User}})
	path, form := railForm(t, page)
	railTicks(t, form, page, personal)
	resp := htmxPOST(t, a, c, path, form)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ticking another collection's checkbox answered %s: %s", resp.Status, resp.Text)
	}
	if !strings.Contains(resp.Text, work) {
		t.Errorf("the answer does not hold the calendar's edit page")
	}
	if got := regexp.MustCompile(`<input[^>]*name="cal"[^>]*value="[^"]*"[^>]*checked`).FindAllString(resp.Text, -1); len(got) == 0 {
		t.Errorf("the answer's rail holds no tick")
	}
}
