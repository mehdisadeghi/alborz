package mail

import (
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// A FETCH that omits ENVELOPE must not panic the merged sorted list.
func TestUnifiedSortSurvivesAMissingEnvelope(_ *testing.T) {
	a := IMAPMessage{}
	b := IMAPMessage{FetchMessageBuffer: &imapclient.FetchMessageBuffer{}}
	b.Envelope = &imap.Envelope{}
	for _, key := range []string{"from", "subject"} {
		unifiedLess(key, false)(a, b)
		unifiedLess(key, true)(b, a)
	}
}
