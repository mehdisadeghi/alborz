//go:build !nomotd && !noaddons

package web_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.mehdix.org/alborz/addons/motd"
)

func collection(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheTextOfTheDayIsInTheReadersLanguage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	collection(t, dir, "en.toml", "title = \"Quatrains\"\nauthor = \"Khayyam\"\nlanguage = \"en\"\n"+
		"[[texts]]\nnumber = 1\nurl = \"https://example.org/1\"\ntext = \"\"\"\nFirst line\nSecond line\"\"\"\n")
	collection(t, dir, "fa.toml", "author = \"خیام\"\nlanguage = \"fa\"\n[[texts]]\nnumber = 1\ntext = \"یک بیت\"\n")
	cs, err := motd.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(0, 0).UTC()
	if got := cs.On("en", at); got.Text != "First line\nSecond line" || got.Title != "Quatrains" {
		t.Errorf("the English day = %+v", got)
	}
	if got := cs.On("fa", at); got.Text != "یک بیت" {
		t.Errorf("the Persian day = %+v", got)
	}
}
