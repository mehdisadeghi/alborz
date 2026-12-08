package imapsearch

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"git.mehdix.org/alborz/search"
	"github.com/emersion/go-imap/v2"
)

func TestQueryWidensBareTerms(t *testing.T) {
	for _, tc := range []struct{ in, widened string }{
		{`"hello world"`, `text:"hello world"`},
		{`offer -invoice`, `text:offer -text:invoice`},
		{`-"re: plan" from:eve`, `-text:"re: plan" from:eve`},
		{"hello world", `text:hello text:world`},
		{`after:yesterday`, `text:after:yesterday`},
	} {
		widened := Widened(search.Parse(tc.in))
		if widened != tc.widened {
			t.Errorf("%q widened: got %q, want %q", tc.in, widened, tc.widened)
		}
		if again := Widened(search.Parse(widened)); again != "" {
			t.Errorf("%q widened reads back with bare terms left: %q", tc.in, again)
		}
	}
	if folder, _ := Scope(search.Parse("report -in:trash")); folder != "" {
		t.Errorf("-in:trash scopes the search to %q", folder)
	}
}

// What alborz reads of a query itself, its keys, states, units and scope, it reads in any case; the
// text is the server's to match.
func TestQueryReadsItsOwnWordsInAnyCase(t *testing.T) {
	now := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	for _, pair := range [][2]string{
		{"FROM:eve", "from:eve"},
		{"Is:UNREAD", "is:unread"},
		{"is:Starred", "is:flagged"},
		{"newer_than:2D", "newer_than:2d"},
		{"Older_Than:3W", "older_than:3w"},
		{"newer_than:1M", "newer_than:1m"},
		{"older_than:1Y", "older_than:1y"},
		{"larger:5M", "larger:5m"},
		{"smaller:10K", "smaller:10k"},
	} {
		if !reflect.DeepEqual(Of(search.Parse(pair[0]), false, now), Of(search.Parse(pair[1]), false, now)) {
			t.Errorf("%q and %q ask the server for different things", pair[0], pair[1])
		}
	}
	for _, query := range []string{"in:ANYWHERE", "IN:All", "in:anywhere"} {
		if _, everywhere := Scope(search.Parse(query)); !everywhere {
			t.Errorf("%q does not search every folder", query)
		}
	}
}

// A bare term reaches the headers, and the whole message only where the server has an index; a run of
// words is asked word by word, and a quoted phrase as one string.
func TestOfAsksTheServerWordByWord(t *testing.T) {
	now := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		query   string
		indexed bool
		texts   []string
		headers []string
	}{
		{"report", false, nil, []string{"report"}},
		{"report", true, []string{"report"}, nil},
		{"report design", false, nil, []string{"report", "design"}},
		{`"report design"`, false, nil, []string{"report design"}},
		{"report -design", false, nil, []string{"design", "report"}},
		{"from:eve", false, nil, []string{"eve"}},
		{"text:report", true, []string{"report"}, nil},
	} {
		c := Of(search.Parse(tc.query), tc.indexed, now)
		if got := asked(c, "text"); !slices.Equal(got, tc.texts) {
			t.Errorf("%q asked TEXT %q, want %q", tc.query, got, tc.texts)
		}
		if got := asked(c, "header"); !slices.Equal(got, tc.headers) {
			t.Errorf("%q asked headers %q, want %q", tc.query, got, tc.headers)
		}
	}
}

// asked are the strings a criteria searches for, of one kind, each once in the order it meets them.
func asked(c *imap.SearchCriteria, kind string) []string {
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	var walk func(*imap.SearchCriteria)
	walk = func(c *imap.SearchCriteria) {
		for _, s := range c.Text {
			if kind == "text" {
				add(s)
			}
		}
		for _, kv := range c.Header {
			if kind == "header" {
				add(kv.Value)
			}
		}
		for i := range c.Not {
			walk(&c.Not[i])
		}
		for i := range c.Or {
			walk(&c.Or[i][0])
			walk(&c.Or[i][1])
		}
	}
	walk(c)
	return out
}
