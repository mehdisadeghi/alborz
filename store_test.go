package alborz

import (
	"os"
	"sync"
	"testing"
	"time"

	"git.mehdix.org/alborz/internal/seal"
)

func TestStoredEntryEnvelopeKeepsItsValueAndTime(t *testing.T) {
	wrapped, err := wrapValue([]byte(`{"shown":true}`), 42)
	if err != nil {
		t.Fatal(err)
	}
	value, updated := unwrapValue(wrapped)
	if string(value) != `{"shown":true}` || updated != 42 {
		t.Fatalf("unwrapValue: %s, %d", value, updated)
	}
}

func TestUnwrapValueReadsLegacyEntriesAsThemselves(t *testing.T) {
	value, updated := unwrapValue([]byte(`["a","b"]`))
	if string(value) != `["a","b"]` || updated != 0 {
		t.Fatalf("legacy array: %s, %d", value, updated)
	}
	// A legacy object that happens to hold a value field is not an envelope.
	value, updated = unwrapValue([]byte(`{"value":"other program","kept":1}`))
	if string(value) != `{"value":"other program","kept":1}` || updated != 0 {
		t.Fatalf("legacy object: %s, %d", value, updated)
	}
}

func TestForgetDropsOnlyTheWrittenEntry(t *testing.T) {
	s := &imapMetadataStore{held: map[string]heldEntry{
		"services":  {v: []byte("one"), at: time.Now()},
		"dav.peers": {v: []byte("two"), at: time.Now()},
	}}
	s.forget("services")
	if _, ok := s.held["services"]; ok {
		t.Fatal("written entry still held")
	}
	if _, ok := s.held["dav.peers"]; !ok {
		t.Fatal("unrelated entry dropped with the write")
	}
}

func TestGetServesHeldEnvelope(t *testing.T) {
	wrapped, err := wrapValue([]byte(`{"shown":true}`), 7)
	if err != nil {
		t.Fatal(err)
	}
	s := &imapMetadataStore{held: map[string]heldEntry{"caldav.settings": {v: wrapped, at: time.Now()}}}
	var out struct {
		Shown bool `json:"shown"`
	}
	if err := s.Get(t.Context(), "caldav.settings", &out); err != nil {
		t.Fatal(err)
	}
	if !out.Shown {
		t.Fatal("held envelope did not unwrap")
	}
}

func testFileCache(t *testing.T) *settingsFileCache {
	t.Helper()
	root, err := seal.ParseRoot("YLZFnivEgqo-9cIJcqU6wOS7LhhCrXtgxRvYHoQ6NmA=")
	if err != nil {
		t.Fatal(err)
	}
	return newSettingsFileCache(t.TempDir(), root.Key("alborz.settings-cache"), root.Names())
}

func TestCacheKeepsAndServesEntries(t *testing.T) {
	r := testFileCache(t)
	if _, ok := r.get("a@example.com", "services"); ok {
		t.Fatal("cache served before a write")
	}
	if err := r.put("a@example.com", "services", []byte(`{"own":"x"}`), 99, nil); err != nil {
		t.Fatal(err)
	}
	entry, ok := r.get("a@example.com", "services")
	if !ok || string(entry.Value) != `{"own":"x"}` || entry.At != 99 {
		t.Fatalf("get: %+v, %v", entry, ok)
	}
	if err := r.forget("a@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.get("a@example.com", "services"); ok {
		t.Fatal("cache served after forget")
	}
}

func TestCacheKeepsEachKeyAndAccountApart(t *testing.T) {
	r := testFileCache(t)
	if err := r.put("a@example.com", "services", []byte(`1`), 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.put("a@example.com", "profile", []byte(`2`), 2, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.put("b@example.com", "services", []byte(`3`), 3, nil); err != nil {
		t.Fatal(err)
	}
	for pair, want := range map[[2]string]string{
		{"a@example.com", "services"}: "1",
		{"a@example.com", "profile"}:  "2",
		{"b@example.com", "services"}: "3",
	} {
		entry, ok := r.get(pair[0], pair[1])
		if !ok || string(entry.Value) != want {
			t.Fatalf("get(%s, %s): %+v, %v", pair[0], pair[1], entry, ok)
		}
	}
	if _, ok := r.get("b@example.com", "profile"); ok {
		t.Fatal("one account's cache served another's")
	}
	if err := r.delete("a@example.com", "services"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.get("a@example.com", "services"); ok {
		t.Fatal("deleted entry served")
	}
	if _, ok := r.get("a@example.com", "profile"); !ok {
		t.Fatal("delete dropped another key")
	}
}

func TestCacheKeepsConcurrentPuts(t *testing.T) {
	r := testFileCache(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			_ = r.put("a@example.com", "key-"+itoa(i), []byte(`1`), 1, nil)
		})
	}
	wg.Wait()
	for i := range 8 {
		if _, ok := r.get("a@example.com", "key-"+itoa(i)); !ok {
			t.Fatalf("concurrent put %d lost", i)
		}
	}
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return "10"
}

func TestCachePutDropsWhatKeepRejects(t *testing.T) {
	r := testFileCache(t)
	if err := r.put("a@example.com", "services", []byte(`1`), 1, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.get("a@example.com", "services"); ok {
		t.Fatal("keep rejected the write but it was cached")
	}
}

func TestCacheForgetRacesWithPut(t *testing.T) {
	r := testFileCache(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = r.put("a@example.com", "key-"+itoa(i), []byte(`1`), 1, nil)
		}()
		go func() {
			defer wg.Done()
			_ = r.forget("a@example.com")
		}()
	}
	wg.Wait()
	// The file must be either gone or whole; a torn or resurrected partial state is a bug.
	if _, err := os.Stat(r.path("a@example.com")); err == nil {
		if _, err := r.load("a@example.com"); err != nil {
			t.Fatalf("cache file unreadable after forget/put race: %v", err)
		}
	}
}

func TestCacheableExcludesReconciledAndSecretEntries(t *testing.T) {
	for _, key := range []string{keyEntry, "caldav.subscriptions", "http-password"} {
		if cacheable(key) {
			t.Fatalf("%s may serve from the durable cache", key)
		}
	}
	for _, key := range []string{"services", "dav.peers", "caldav.settings", "profile"} {
		if !cacheable(key) {
			t.Fatalf("%s must serve from the durable cache", key)
		}
	}
}
