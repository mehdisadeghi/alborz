package fts

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.mehdix.org/alborz/internal/kv"
	"git.mehdix.org/alborz/internal/kv/bolt"
	"git.mehdix.org/alborz/internal/seal"
	"git.mehdix.org/alborz/search"
)

func testRoot(t *testing.T, fill byte) seal.Root {
	t.Helper()
	key := bytes.Repeat([]byte{fill}, seal.KeySize)
	root, err := seal.ParseRoot(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// newIndex opens a fresh index file for account in its own directory.
func newIndex(t *testing.T, root seal.Root, account string) *Index {
	t.Helper()
	ix, err := Open(t.TempDir(), root, account, DefaultAlgo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func sampleDocs() []search.Document {
	return []search.Document{
		{
			Account: "alice@example.org", Folder: "INBOX", UIDValidity: 1, UID: 1,
			Date: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), Size: 1200,
			Subject: "Grüße aus der Hauptstraße", From: "Jürgen Weiß <juergen@example.org>",
			To:   "Maryam <maryam@example.org>",
			Body: "Let's meet tomorrow. می\u200cخواهیم درباره پروژه صحبت کنیم.",
		},
		{
			Account: "alice@example.org", Folder: "INBOX", UIDValidity: 1, UID: 2,
			Date: time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC), Size: 250000,
			Subject: "Project update مریم", From: "Maryam <maryam@example.org>",
			To:   "Jürgen Weiß <juergen@example.org>",
			Body: "The پروژه is ready. See attached.", HasAttachment: true,
		},
		{
			Account: "alice@example.org", Folder: "Sent", UIDValidity: 1, UID: 9,
			Date: time.Date(2026, 2, 20, 9, 0, 0, 0, time.UTC), Size: 500,
			Subject: "Re: invoice", From: "Me <me@example.org>",
			To: "billing@vendor.example", Body: "Payment sent.",
		},
	}
}

func ids(hits []search.Hit) map[uint32]bool {
	out := map[uint32]bool{}
	for _, h := range hits {
		out[h.UID] = true
	}
	return out
}

func TestIndexAnswersWordsFieldsAndFolding(t *testing.T) {
	ix := newIndex(t, testRoot(t, 7), "alice@example.org")
	ctx := context.Background()
	if err := ix.IndexMessages(ctx, sampleDocs()); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		query string
		want  []uint32
	}{
		{"hauptstraße", []uint32{1}},
		{"HAUPTSTRASSE", []uint32{1}},
		{"پروژه", []uint32{1, 2}},
		{"مريم", []uint32{2}}, // Arabic yeh finds Persian yeh
		{"from:weiss", []uint32{1}},
		{"from:juergen", []uint32{1}},
		{"to:maryam", []uint32{1}},
		{"subject:update", []uint32{2}},
		{"body:ready", []uint32{2}},
		{"has:attachment", []uint32{2}},
		{"پروژه -has:attachment", []uint32{1}},
		{"in:Sent invoice", []uint32{9}},
		{"in:INBOX from:maryam پروژه", []uint32{2}},
	}
	for _, tc := range cases {
		hits, err := ix.Search(ctx, "alice@example.org", search.Parse(tc.query))
		if err != nil {
			t.Errorf("Search(%q): %v", tc.query, err)
			continue
		}
		got := ids(hits)
		if len(got) != len(tc.want) {
			t.Errorf("Search(%q) found %v, want %v", tc.query, got, tc.want)
			continue
		}
		for _, uid := range tc.want {
			if !got[uid] {
				t.Errorf("Search(%q) found %v, want %v", tc.query, got, tc.want)
			}
		}
	}
}

func TestIndexFiltersByDateSizeAndPhrase(t *testing.T) {
	ix := newIndex(t, testRoot(t, 7), "alice@example.org")
	ctx := context.Background()
	if err := ix.IndexMessages(ctx, sampleDocs()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		want  []uint32
	}{
		{"after:2026-03-01", []uint32{1, 2}},
		{"before:2026-03-01", []uint32{9}},
		{"larger:100k", []uint32{2}},
		{"smaller:10k", []uint32{1, 9}},
		{"has:attachment after:2026-03-05", []uint32{2}},
		{`body:"is ready"`, []uint32{2}},
		{`body:"ready is"`, nil},
	} {
		hits, err := ix.Search(ctx, "alice@example.org", search.Parse(tc.query))
		if err != nil {
			t.Errorf("Search(%q): %v", tc.query, err)
			continue
		}
		got := ids(hits)
		if len(got) != len(tc.want) {
			t.Errorf("Search(%q) found %v, want %v", tc.query, got, tc.want)
			continue
		}
		for _, uid := range tc.want {
			if !got[uid] {
				t.Errorf("Search(%q) found %v, want %v", tc.query, got, tc.want)
			}
		}
	}
	for _, q := range []string{"is:unread", "unknown:value", "after:notaday"} {
		if _, err := ix.Search(ctx, "alice@example.org", search.Parse(q)); !errors.Is(err, search.ErrUnsupportedQuery) {
			t.Errorf("Search(%q) returned %v, want ErrUnsupportedQuery", q, err)
		}
	}
}

func TestReindexForgetAndDeleteAccount(t *testing.T) {
	ix := newIndex(t, testRoot(t, 7), "a@example.org")
	ctx := context.Background()
	doc := search.Document{Account: "a@example.org", Folder: "INBOX", UIDValidity: 1, UID: 1, Body: "alpha beta"}
	if err := ix.IndexMessage(ctx, doc); err != nil {
		t.Fatal(err)
	}
	doc.Body = "gamma delta"
	if err := ix.IndexMessage(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if hits, _ := ix.Search(ctx, "a@example.org", search.Parse("alpha")); len(hits) != 0 {
		t.Errorf("reindexed message still found by the old word: %v", hits)
	}
	if hits, _ := ix.Search(ctx, "a@example.org", search.Parse("gamma")); len(hits) != 1 {
		t.Errorf("reindexed message not found by the new word: %v", hits)
	}

	// Changing UIDVALIDITY drops the folder's old documents.
	doc.UIDValidity, doc.Body = 2, "omega"
	if err := ix.IndexMessage(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if hits, _ := ix.Search(ctx, "a@example.org", search.Parse("gamma")); len(hits) != 0 {
		t.Errorf("a changed UIDVALIDITY kept the old document: %v", hits)
	}
	if hits, _ := ix.Search(ctx, "a@example.org", search.Parse("omega")); len(hits) != 1 {
		t.Errorf("new UIDVALIDITY's document not found: %v", hits)
	}

	if err := ix.DeleteAccount(ctx, "a@example.org"); err != nil {
		t.Fatal(err)
	}
	if hits, _ := ix.Search(ctx, "a@example.org", search.Parse("omega")); len(hits) != 0 {
		t.Errorf("deleted account still has hits: %v", hits)
	}
}

func TestIndexValuesAreSealedAndNamesHashed(t *testing.T) {
	root := testRoot(t, 7)
	dir := t.TempDir()
	ix, err := Open(dir, root, "alice@example.org", DefaultAlgo)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ctx := context.Background()
	doc := search.Document{
		Account: "alice@example.org", Folder: "INBOX", UIDValidity: 1, UID: 1,
		Subject: "SECRETSUBJECT", Body: "zanzibarquux",
	}
	if err := ix.IndexMessage(ctx, doc); err != nil {
		t.Fatal(err)
	}
	ix.Close()
	db, err := bolt.Open(filepath.Join(dir, "index", FileName(root, "alice@example.org", DefaultAlgo)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	wrongRoot := testRoot(t, 9)
	if err := db.View(func(tx kv.Tx) error {
		return tx.Scan("", func(k string, v []byte) error {
			for _, needle := range []string{"zanzibarquux", "SECRETSUBJECT", "INBOX"} {
				if bytes.Contains([]byte(k), []byte(needle)) || bytes.Contains(v, []byte(needle)) {
					t.Errorf("index record leaked %q in key or value", needle)
				}
			}
			// Same file, wrong key: unsealing must fail. A different root
			// names a different file, so this checks the seal itself.
			if _, err := wrongRoot.Key("alborz.search").Open(v); err == nil {
				t.Error("a stored value unsealed under the wrong key")
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func TestFolderStateAndCompleteMarker(t *testing.T) {
	ix := newIndex(t, testRoot(t, 7), "alice@example.org")
	ctx := context.Background()
	if _, complete, err := ix.FolderState(ctx, "a@example.org", "INBOX"); err != nil || complete {
		t.Fatalf("unknown folder state = %v, %v", complete, err)
	}
	if err := ix.MarkComplete(ctx, "a@example.org", "INBOX", 3, 42); err != nil {
		t.Fatal(err)
	}
	validity, complete, err := ix.FolderState(ctx, "a@example.org", "INBOX")
	if err != nil || !complete || validity != 3 {
		t.Fatalf("complete folder state = %d, %v, %v", validity, complete, err)
	}
	// Indexing into a complete empty folder keeps the complete marker.
	if err := ix.IndexMessage(ctx, search.Document{Account: "a@example.org", Folder: "INBOX", UIDValidity: 3, UID: 1, Body: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := ix.ForgetFolder(ctx, "a@example.org", "INBOX"); err != nil {
		t.Fatal(err)
	}
	if _, complete, err := ix.FolderState(ctx, "a@example.org", "INBOX"); err != nil || complete {
		t.Fatalf("forgotten folder still complete: %v, %v", complete, err)
	}
}

func TestStoredDocumentsAreTheCorpus(t *testing.T) {
	ix := newIndex(t, testRoot(t, 7), "alice@example.org")
	ctx := context.Background()
	docs := sampleDocs()
	if err := ix.IndexMessages(ctx, docs); err != nil {
		t.Fatal(err)
	}
	got, err := ix.Documents(ctx, "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(docs) {
		t.Fatalf("Documents returned %d, want %d", len(got), len(docs))
	}
	found := false
	for _, d := range got {
		if d.UID == 1 && d.Body == docs[0].Body && d.Subject == docs[0].Subject {
			found = true
		}
	}
	if !found {
		t.Error("stored document text is not readable from the corpus")
	}
}

// An appended document keeps the stored body and adds the new one, so opening a
// single part never drops the rest of the message from the index.
func TestAppendKeepsTheStoredBody(t *testing.T) {
	ix := newIndex(t, testRoot(t, 7), "alice@example.org")
	ctx := context.Background()
	base := search.Document{Account: "alice@example.org", Folder: "INBOX", UIDValidity: 1, UID: 1, Subject: "Parts"}
	base.Body = "first part"
	if err := ix.IndexMessage(ctx, base); err != nil {
		t.Fatal(err)
	}
	appended := base
	appended.Body = "second part"
	appended.Append = true
	if err := ix.IndexMessage(ctx, appended); err != nil {
		t.Fatal(err)
	}
	// Opening the same part a third time adds nothing twice.
	if err := ix.IndexMessage(ctx, appended); err != nil {
		t.Fatal(err)
	}
	got, err := ix.Documents(ctx, "alice@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Body != "first part second part" {
		t.Errorf("appended document body = %q, want both parts kept", got[0].Body)
	}
}

// The index lives in its own file beside the data file, and one account may keep
// an index per algorithm at once.
func TestTheIndexIsItsOwnFileAndAlgorithmsCoexist(t *testing.T) {
	root := testRoot(t, 7)
	dir := t.TempDir()
	data, err := bolt.Open(filepath.Join(dir, "alborz.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()

	one, err := Open(dir, root, "alice@example.org", DefaultAlgo)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	two, err := Open(dir, root, "alice@example.org", "v2")
	if err != nil {
		t.Fatal(err)
	}
	defer two.Close()
	ctx := context.Background()
	for _, ix := range []*Index{one, two} {
		if err := ix.IndexMessage(ctx, search.Document{
			Account: "alice@example.org", Folder: "INBOX", UIDValidity: 1, UID: 1,
			Subject: "Coexist", Body: "quietneighbor",
		}); err != nil {
			t.Fatal(err)
		}
		hits, err := ix.Search(ctx, "alice@example.org", search.Parse("quietneighbor"))
		if err != nil || len(hits) != 1 {
			t.Fatalf("algorithm's own index answered %v, %v; want its own hit", hits, err)
		}
	}
	if FileName(root, "alice@example.org", DefaultAlgo) == FileName(root, "alice@example.org", "v2") {
		t.Error("two algorithms of one account share a file name")
	}
	for _, algo := range []string{DefaultAlgo, "v2"} {
		if _, err := os.Stat(filepath.Join(dir, "index", FileName(root, "alice@example.org", algo))); err != nil {
			t.Errorf("index file for %s is not in %s: %v", algo, filepath.Join(dir, "index"), err)
		}
	}
	err = data.View(func(tx kv.Tx) error {
		n := 0
		if err := tx.Scan("", func(string, []byte) error { n++; return nil }); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("the data file holds %d index records, want none", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBareWordsMatchWholeTokensOnly(t *testing.T) {
	ix := newIndex(t, testRoot(t, 7), "alice@example.org")
	ctx := context.Background()
	docs := []search.Document{
		{Account: "alice@example.org", Folder: "INBOX", UIDValidity: 1, UID: 1, Body: "MindFactory reminder"},
		{Account: "alice@example.org", Folder: "INBOX", UIDValidity: 1, UID: 2, Body: "the software factory"},
	}
	if err := ix.IndexMessages(ctx, docs); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		query string
		want  []uint32
	}{
		{"factory", []uint32{2}},     // bare word matches the whole token only
		{"mind", []uint32{}},         // MindFactory is not the word mind
		{"*factory", []uint32{1, 2}}, // suffix finds MindFactory
		{"factory*", []uint32{1, 2}}, // prefix
		{"mindfactory", []uint32{1}}, // whole word
		{"*inder", []uint32{1}},      // substring inside reminder
	}
	for _, tc := range cases {
		hits, err := ix.Search(ctx, "alice@example.org", search.Parse(tc.query))
		if err != nil {
			t.Errorf("Search(%q): %v", tc.query, err)
			continue
		}
		got := ids(hits)
		if len(got) != len(tc.want) {
			t.Errorf("Search(%q) found %v, want %v", tc.query, got, tc.want)
			continue
		}
		for _, uid := range tc.want {
			if !got[uid] {
				t.Errorf("Search(%q) found %v, want %v", tc.query, got, tc.want)
			}
		}
	}
}
