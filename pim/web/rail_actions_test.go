package web_test

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

// railActions are the action links at the rail's bottom, by label.
func railActions(page string) []string {
	rail := Between(page, `<aside id="page-rail">`, `</aside>`)
	out := []string{}
	for _, m := range regexp.MustCompile(`<a[^>]*class="aside-create[^"]*"[^>]*>([^<]+)</a>`).FindAllStringSubmatch(rail, -1) {
		out = append(out, m[1])
	}
	sort.Strings(out)
	return out
}

// The rail holds the same actions on a section's list and on the pages its actions open: entering
// one neither adds nor removes an action, and the open one is the marked row.
func TestTheRailKeepsItsActionsOnThePagesTheyOpen(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ list, new, imp string }{
		"the calendar": {"calendar.month", "New calendar", "Import events"},
		"the tasks":    {"calendar.tasks", "New task list", "Import tasks"},
		"the journal":  {"calendar.journal", "New journal", "Import entries"},
		"the contacts": {"contacts.list", "New address book", "Import contacts"},
		"the filters":  {"filters.list", "New filter", "Import script"},
	} {
		t.Run(name, func(t *testing.T) {
			opts := []Option{}
			if tc.list == "filters.list" {
				// The filters' actions stand on a Sieve account; without its server the section holds none.
				opts = append(opts, WithSieve(Sieve(t)))
			}
			_, c := SignedIn(t, User, opts...)
			list := c.Page(t, tc.list)
			want := railActions(list)
			if len(want) < 2 {
				t.Fatalf("the list's rail holds %v", want)
			}
			rail := Between(list, `<aside id="page-rail">`, `</aside>`)
			// The form the new action opens.
			newLink := regexp.MustCompile(`<a[^>]*href="([^"]+)"[^>]*>` + regexp.QuoteMeta(tc.new) + `</a>`).FindStringSubmatch(rail)
			if newLink == nil {
				t.Fatalf("the list's rail does not hold the %q action", tc.new)
			}
			create := c.Follow(t, strings.ReplaceAll(newLink[1], "&amp;", "&"))
			if got := railActions(create); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("the create form's rail holds %v, want the list's %v", got, want)
			}
			if !strings.Contains(Between(create, `<aside id="page-rail">`, `</aside>`), `aside-create active" aria-current="page"`) {
				t.Errorf("the create form's rail marks no open action")
			}
			// The page the import action opens.
			impLink := regexp.MustCompile(`<a[^>]*href="([^"]+)"[^>]*>` + regexp.QuoteMeta(tc.imp) + `</a>`).FindStringSubmatch(rail)
			if impLink == nil {
				t.Fatalf("the list's rail does not hold the %q action", tc.imp)
			}
			imported := c.Follow(t, strings.ReplaceAll(impLink[1], "&amp;", "&"))
			if got := railActions(imported); strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("the import page's rail holds %v, want the list's %v", got, want)
			}
		})
	}
}
