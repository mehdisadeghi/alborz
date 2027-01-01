package web_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	. "git.mehdix.org/alborz/internal/alborztest"
	"git.mehdix.org/alborz/internal/fts"
	"git.mehdix.org/alborz/search"
)

// Signing in backfills the local index; a query then finds messages by body
// metadata indexed in the background, including attachment presence and List-Id.
func TestBackgroundBackfillIndexesFolders(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithIndex())
	a.SignIn(t, User).Page(t, "mail.mailbox", "INBOX")

	ix, err := fts.Open(a.Server.IndexDir(), a.Server.LoginKey, User, fts.DefaultAlgo)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, complete, err := ix.FolderState(ctx, User, "INBOX")
		if err != nil {
			t.Fatal(err)
		}
		if complete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("INBOX was never backfilled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	hits, err := ix.Search(ctx, User, search.Parse("subject:redesign"))
	if err != nil || len(hits) == 0 {
		t.Fatalf("subject:redesign after backfill: %v, %v", hits, err)
	}
	hits, err = ix.Search(ctx, User, search.Parse("list:discuss"))
	if err != nil || len(hits) == 0 {
		t.Fatalf("list:discuss after backfill: %v, %v", hits, err)
	}
	hits, err = ix.Search(ctx, User, search.Parse("has:attachment"))
	if err != nil || len(hits) == 0 {
		t.Fatalf("has:attachment after backfill: %v, %v", hits, err)
	}

	validity, _, err := ix.FolderState(ctx, User, "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	// Replace UID 1 with a word the upstream fixture does not contain: if the page
	// finds it, the query was answered locally.
	if err := ix.IndexMessage(ctx, search.Document{Account: User, Folder: "INBOX", UIDValidity: validity, UID: 1, Subject: "Local only", Body: "localfindonly"}); err != nil {
		t.Fatal(err)
	}
	page := a.SignIn(t, User).Page(t, "mail.mailbox", "INBOX", url.Values{"query": {"localfindonly"}})
	if uids := MessageUIDs(page); len(uids) != 1 || uids[0] != "1" {
		t.Fatalf("local index query found %v, want UID 1", uids)
	}

}

func TestPinningUsesLocalIndexResultsInTheSelectedFolder(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithIndex())
	c := bothAccounts(t, a)
	folders := []string{"INBOX", "INBOX/Lists"}
	for _, folder := range folders {
		c.Page(t, "mail.mailbox", folder, url.Values{"account": {User}})
	}
	ix, err := fts.Open(a.Server.IndexDir(), a.Server.LoginKey, User, fts.DefaultAlgo)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ctx := context.Background()
	for _, folder := range folders {
		deadline := time.Now().Add(5 * time.Second)
		for {
			progress, err := ix.FolderProgress(ctx, User, folder)
			if err != nil {
				t.Fatal(err)
			}
			if progress.Complete && progress.Current {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s was never backfilled", folder)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	listed := rowUIDs(c.Page(t, "mail.mailbox", "INBOX/Lists", url.Values{"account": {User}, "ipp": {"100"}}))
	if len(listed) < 2 {
		t.Fatalf("the list holds %v, want at least two messages", listed)
	}
	pinned := listed[len(listed)-1]
	resp := c.Post(t, "mail.messages.flag", url.Values{
		"uids": {pinned}, "flags": {"$Pinned"}, "action": {"add"},
	}, "INBOX/Lists")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("pinning answered %s", resp.Status)
	}

	single := c.Page(t, "mail.mailbox", "INBOX/Lists", url.Values{
		"account": {User}, "query": {"Body"}, "ipp": {"1"},
	})
	if got := rowUIDs(single); len(got) != 1 || got[0] != pinned {
		t.Errorf("the local-index page holds %v, want the pin %s", got, pinned)
	}
	merged := c.Page(t, "mail.mailbox", "INBOX/Lists", url.Values{
		"all": {"1"}, "query": {"Body"}, "ipp": {"1"},
	})
	want := User + "|INBOX/Lists|" + pinned
	if got := rowRefs(merged); len(got) != 1 || got[0] != want {
		t.Errorf("the merged local-index page holds %v, want %s", got, want)
	}
}

// New mail arriving after the backfill is indexed incrementally by the watcher.
func TestIncrementalIndexOnNewMail(t *testing.T) {
	t.Parallel()
	a := Alborz(t, WithIndex())
	c := a.SignIn(t, User)
	c.Page(t, "mail.mailbox", "INBOX")

	ix, err := fts.Open(a.Server.IndexDir(), a.Server.LoginKey, User, fts.DefaultAlgo)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	var before fts.FolderProgress
	for {
		if before, err = ix.FolderProgress(ctx, User, "INBOX"); err != nil {
			t.Fatal(err)
		}
		if before.Complete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("INBOX was never backfilled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	uid := a.IMAP.Append(t, "INBOX", "From: Eve <eve@example.org>\r\nTo: <"+User+">\r\nSubject: Arrived\r\n\r\nincrementalword\r\n")
	deadline = time.Now().Add(5 * time.Second)
	for {
		after, err := ix.FolderProgress(ctx, User, "INBOX")
		if err != nil {
			t.Fatal(err)
		}
		if after.Complete && after.UIDNext > before.UIDNext {
			hits, err := ix.Search(ctx, User, search.Parse("incrementalword"))
			if err != nil {
				t.Fatal(err)
			}
			if len(hits) == 1 && hits[0].UID == uint32(uid) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("new message UID %d was not indexed incrementally", uid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
