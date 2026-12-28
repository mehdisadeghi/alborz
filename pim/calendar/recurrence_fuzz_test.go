package calendar

import (
	"testing"

	"github.com/alborzmail/go-recur"
)

// FuzzRecurRuleParsing feeds untrusted RRULE fragments to go-recur, including
// calendars with non-Gregorian scales, and requires no panic.
func FuzzRecurRuleParsing(f *testing.F) {
	for _, seed := range []string{
		"FREQ=DAILY;COUNT=3",
		"FREQ=WEEKLY;BYDAY=MO,WE",
		"FREQ=MONTHLY;RSCALE=GREGORIAN;SKIP=BACKWARD",
		"FREQ=YEARLY;BYMONTH=1;BYMONTHDAY=31",
		"FREQ=MONTHLY;BYMONTHDAY=30;RSCALE=ISLAMIC-CIVIL",
		"not a rule",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, raw string) {
		rule, err := recur.Parse(raw)
		if err != nil {
			return
		}
		_ = plain(rule)
		_ = rule.String()
	})
}
