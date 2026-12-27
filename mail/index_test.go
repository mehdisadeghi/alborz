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

func TestMessageTextReadsPartsAndTextAttachments(t *testing.T) {
	raw := "From: Eve <eve@example.org>\r\n" +
		"To: Me <me@example.org>\r\n" +
		"Subject: Mixed\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nPlain words\r\n" +
		"--b\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>HTML <b>words</b></p>\r\n" +
		"--b\r\nContent-Type: text/plain; charset=utf-8\r\n" +
		"Content-Disposition: attachment; filename=\"notes.txt\"\r\n\r\nAttached words\r\n" +
		"--b\r\nContent-Type: application/octet-stream\r\n\r\nBINARYDATA\r\n" +
		"--b--\r\n"
	got := messageText(strings.NewReader(raw))
	for _, want := range []string{"Plain words", "HTML", "Attached words"} {
		if !strings.Contains(got, want) {
			t.Errorf("messageText = %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "BINARYDATA") {
		t.Errorf("messageText included binary attachment: %q", got)
	}
}
