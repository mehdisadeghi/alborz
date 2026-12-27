package mail

import (
	"io"
	"strings"
	"testing"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/textproto"
)

func TestPartTextExtractsPlainAndHTMLWithoutConsuming(t *testing.T) {
	plain := func() *message.Entity {
		var h textproto.Header
		h.Set("Content-Type", "text/plain; charset=utf-8")
		e, err := message.New(message.Header{Header: h}, strings.NewReader("Hello plain body"))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}()
	if got := partText(plain); got != "Hello plain body" {
		t.Errorf("plain part text = %q", got)
	}
	if rest, _ := io.ReadAll(plain.Body); string(rest) != "Hello plain body" {
		t.Errorf("part text read consumed the part: %q", rest)
	}

	var h textproto.Header
	h.Set("Content-Type", "text/html; charset=utf-8")
	html, err := message.New(message.Header{Header: h}, strings.NewReader("<p>Hello <b>HTML</b> body</p>"))
	if err != nil {
		t.Fatal(err)
	}
	got := partText(html)
	if !strings.Contains(got, "Hello") || !strings.Contains(got, "HTML") || !strings.Contains(got, "body") {
		t.Errorf("HTML part text = %q", got)
	}
	if strings.Contains(got, "<p>") {
		t.Errorf("HTML part text kept markup: %q", got)
	}
}
