package mail

import (
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// A FETCH that omits ENVELOPE must not panic the merged sorted list.
func TestUnifiedSortSurvivesAMissingEnvelope(_ *testing.T) {
	a := IMAPMessage{}
	b := IMAPMessage{FetchMessageBuffer: &imapclient.FetchMessageBuffer{}}
	b.Envelope = &imap.Envelope{}
	for _, key := range []string{"", "from", "subject", "size", "account", "starred"} {
		unifiedLess(key, false)(a, b)
		unifiedLess(key, true)(b, a)
		unifiedLess(key, false)(a, a)
	}
}

func TestUnifiedSortKeepsPinnedFirst(t *testing.T) {
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	older := IMAPMessage{FetchMessageBuffer: &imapclient.FetchMessageBuffer{InternalDate: at}}
	pinned := IMAPMessage{FetchMessageBuffer: &imapclient.FetchMessageBuffer{
		Flags: []imap.Flag{PinFlag}, InternalDate: at.Add(-time.Hour),
	}}
	for _, key := range []string{"", "date", "subject"} {
		less := unifiedLess(key, true)
		if less(pinned, older) >= 0 || less(older, pinned) <= 0 {
			t.Errorf("sort %q did not put the pinned message first", key)
		}
	}
}
