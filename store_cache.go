package alborz

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"git.mehdix.org/alborz/internal/seal"
)

// settingsFileCache keeps METADATA entries alborz last read, as sealed files in the cache
// directory. It is removable: nothing here is authoritative, and a miss or a bad file is a
// fetch, not an error. Sealed under the instance's key, like the session records, because
// the cache is disposable and must open before the account's own key is read.
type settingsFileCache struct {
	// mu serializes read-modify-write of each account's file: two requests
	// writing at once must not lose one another's entries.
	mu    sync.Mutex
	dir   string
	key   *seal.Key
	names seal.Names
}

func newSettingsFileCache(dir string, key *seal.Key, names seal.Names) *settingsFileCache {
	return &settingsFileCache{dir: dir, key: key, names: names}
}

type cacheEntry struct {
	Value json.RawMessage `json:"v"`
	// At is the unix time the value was read.
	At int64 `json:"at"`
}

func (c *settingsFileCache) path(account string) string {
	return filepath.Join(c.dir, "settings", c.names.Of(account)+".json")
}

func (c *settingsFileCache) load(account string) (map[string]cacheEntry, error) {
	raw, err := os.ReadFile(c.path(account))
	if err != nil {
		return nil, err
	}
	plain, err := c.key.Open(raw)
	if err != nil {
		return nil, err
	}
	var entries map[string]cacheEntry
	if err := json.Unmarshal(plain, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// put keeps a value as read at at. keep, when given, is checked under the cache lock, so a
// write that crossed an invalidation cannot stamp a stale value as fresh after it.
func (c *settingsFileCache) put(account, key string, value []byte, at int64, keep func() bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if keep != nil && !keep() {
		return nil
	}
	entries, _ := c.load(account)
	if entries == nil {
		entries = map[string]cacheEntry{}
	}
	entries[key] = cacheEntry{Value: value, At: at}
	return c.save(account, entries)
}

func (c *settingsFileCache) save(account string, entries map[string]cacheEntry) error {
	plain, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	path := c.path(account)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(c.key.Seal(plain)); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (c *settingsFileCache) get(account, key string) (cacheEntry, bool) {
	entries, err := c.load(account)
	if err != nil {
		return cacheEntry{}, false
	}
	entry, ok := entries[key]
	return entry, ok
}

func (c *settingsFileCache) delete(account, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := c.load(account)
	if err != nil {
		return nil
	}
	delete(entries, key)
	if len(entries) == 0 {
		return os.Remove(c.path(account))
	}
	return c.save(account, entries)
}

func (c *settingsFileCache) forget(account string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return os.Remove(c.path(account))
}
