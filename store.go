package alborz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"git.mehdix.org/alborz/internal/record"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// ErrNoStoreEntry is returned by Store.Get when the entry doesn't exist.
var ErrNoStoreEntry = fmt.Errorf("alborz: no such entry in store")

// Store keeps an account's settings.
// It must not be used from inside Login.DoIMAP.
type Store interface {
	Get(ctx context.Context, key string, out any) error
	Put(ctx context.Context, key string, v any) error
}

// Settings is a Store that can list and forget what it holds.
type Settings interface {
	Store
	Entries(ctx context.Context) ([]string, error)
	Forget(ctx context.Context) error
	// OnServer reports whether the account's own server holds them.
	OnServer() bool
}

// turn names an entry of an account's, whose changes take turns.
type turn struct{ account, key string }

// Update reads the entry at key into v, has edit change v and writes it back; an edit that fails writes
// nothing. Two quick changes would each write what they read and the later would lose the earlier, so one
// account's changes of an entry take turns. A write that finds another program's write landed between its
// read and its write is retried from the read, so the later change keeps the earlier one.
func (l *Login) Update(ctx context.Context, key string, v any, edit func() error) error {
	mu, _ := l.manager.turns.LoadOrStore(turn{l.username, key}, new(sync.Mutex))
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	// Callers pass a starting value (a profile in force, for instance) that a
	// missing entry must keep. Snapshot it and restore it each attempt: a retry
	// must not keep fields the first edit set but the server's value omits,
	// since Unmarshal leaves absent fields untouched.
	snapshot := reflect.New(reflect.ValueOf(v).Elem().Type())
	snapshot.Elem().Set(reflect.ValueOf(v).Elem())
	for attempt := 0; ; attempt++ {
		// What this request, or this login, read before its turn may be what the change before it overwrote.
		// The durable cache is bypassed too: edit must run on what the server holds now.
		reflect.ValueOf(v).Elem().Set(snapshot.Elem())
		memoOf(ctx).forget(l, key)
		l.manager.forgetStored(l.username, key)
		if err := l.store.Get(withFreshStore(ctx), key, v); err != nil && err != ErrNoStoreEntry {
			return err
		}
		if err := edit(); err != nil {
			return err
		}
		if err := l.store.Put(ctx, key, v); err != nil {
			if errors.Is(err, errStoreContended) && attempt < 2 {
				continue
			}
			return err
		}
		return nil
	}
}

// Untick is what is left out of a choice after a form showed shown and ticked ticked; one the form did
// not show keeps its choice.
func Untick(left, shown, ticked []string) []string {
	kept := slices.DeleteFunc(slices.Clone(left), func(v string) bool { return slices.Contains(shown, v) })
	for _, v := range shown {
		if !slices.Contains(ticked, v) && !slices.Contains(kept, v) {
			kept = append(kept, v)
		}
	}
	return kept
}

// newStore runs under the manager's lock.
func (sm *loginManager) newStore(login *Login) (Store, error) {
	var metadata bool
	err := login.DoIMAP(func(c *imapclient.Client) error {
		metadata = c.Caps().Has(imap.CapMetadata) || c.Caps().Has(imap.CapMetadataServer)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if metadata {
		return &imapMetadataStore{login: login, cache: sm.storeCache}, nil
	}
	if !sm.warnedNoMetadata {
		sm.warnedNoMetadata = true
		sm.logger.Print("Upstream IMAP server doesn't support the METADATA extension, keeping account settings in alborz's own store")
	}
	return localStore{records: sm.settings, account: login.Username(), login: login}, nil
}

type imapMetadataStore struct {
	login *Login
	// cache is alborz's removable copy of the entries in the cache directory, so a page
	// need not ask the server again.
	cache *settingsFileCache

	// held are the entries this login read, so a page does not ask the server for them again;
	// gens counts writes per entry, so a read that crossed one is not kept; reading are the
	// fetches under way. Invalidation is per entry: a write to one entry must not cost the
	// others a fetch.
	mu         sync.Mutex
	held       map[string]heldEntry
	reading    map[string]chan struct{}
	gens       map[string]uint64
	prefetched bool
}

type heldEntry struct {
	v  []byte
	at time.Time
}

// storeHeldFor bounds how late a change another program made to the server's entries shows.
const storeHeldFor = time.Minute

// storeCacheFor bounds how long a durable cache entry serves without asking the server; a write
// through alborz refreshes it at once.
const storeCacheFor = 5 * time.Minute

// forget drops what the login holds of one entry, after a write to it.
func (s *imapMetadataStore) forget(key string) {
	s.mu.Lock()
	if s.gens == nil {
		s.gens = map[string]uint64{}
	}
	s.gens[key]++
	delete(s.held, key)
	s.mu.Unlock()
}

// forgetStored drops what every login of account holds of one entry, so a write made through
// one is read by all.
func (sm *loginManager) forgetStored(account, key string) {
	sm.locker.Lock()
	defer sm.locker.Unlock()
	for l := range sm.logins {
		if s, ok := l.store.(*imapMetadataStore); ok && l.username == account {
			s.forget(key)
		}
	}
}

// forgetAllStored drops what every login of account holds of every entry, including reads in
// flight, so none of them repopulates the held entries from a stale generation.
func (sm *loginManager) forgetAllStored(account string) {
	sm.locker.Lock()
	defer sm.locker.Unlock()
	for l := range sm.logins {
		if s, ok := l.store.(*imapMetadataStore); ok && l.username == account {
			s.mu.Lock()
			if s.gens == nil {
				s.gens = map[string]uint64{}
			}
			for key := range s.held {
				s.gens[key]++
			}
			for key := range s.reading {
				s.gens[key]++
			}
			s.held = nil
			s.mu.Unlock()
		}
	}
}

// hotKeys are the entries a DAV page reads, fetched together on a cold store so one request
// costs one round trip instead of one per entry.
var hotKeys = []string{"services", "dav.peers", "caldav.settings", "caldav.subscriptions", "carddav.settings", "carddav.previous", "base.settings", "profile"}

// read is the entry as this login last read it, then as alborz's durable cache holds it, else as the
// server holds it now; pages asking at once share one fetch.
func (s *imapMetadataStore) read(ctx context.Context, key string) ([]byte, error) {
	for {
		s.mu.Lock()
		if e, ok := s.held[key]; ok && time.Since(e.at) < storeHeldFor {
			s.mu.Unlock()
			return e.v, nil
		}
		if wait, ok := s.reading[key]; ok {
			s.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if s.reading == nil {
			s.reading = map[string]chan struct{}{}
		}
		if s.gens == nil {
			s.gens = map[string]uint64{}
		}
		// A cold store fetches the hot keys together, claiming every one of them so a
		// concurrent read waits on the same fetch instead of starting its own.
		prefetch := !s.prefetched && slices.Contains(hotKeys, key)
		claimed := []string{key}
		if prefetch {
			claimed = hotKeys
		}
		done := make(chan struct{})
		for _, k := range claimed {
			if _, busy := s.reading[k]; !busy {
				s.reading[k] = done
			}
		}
		gens := make(map[string]uint64, len(claimed))
		for _, k := range claimed {
			gens[k] = s.gens[k]
		}
		s.mu.Unlock()

		if !freshStore(ctx) {
			if v, ok := s.cached(key); ok {
				s.mu.Lock()
				for _, k := range claimed {
					delete(s.reading, k)
				}
				close(done)
				if s.gens[key] == gens[key] {
					if s.held == nil {
						s.held = map[string]heldEntry{}
					}
					s.held[key] = heldEntry{v, time.Now()}
				}
				s.mu.Unlock()
				return v, nil
			}
		}

		var v []byte
		var err error
		if prefetch {
			v, err = s.prefetch(ctx, key, gens)
		} else {
			v, err = s.fetch(ctx, key, func(k string) bool { s.mu.Lock(); defer s.mu.Unlock(); return s.gens[k] == gens[k] })
		}
		s.mu.Lock()
		for _, k := range claimed {
			delete(s.reading, k)
		}
		close(done)
		if err == nil && s.gens[key] == gens[key] {
			if s.held == nil {
				s.held = map[string]heldEntry{}
			}
			s.held[key] = heldEntry{v, time.Now()}
		}
		s.mu.Unlock()
		return v, err
	}
}

// cacheable reports whether a key may serve from the durable cache. Subscriptions are reconciled
// on every page load, and the account's own key and passwords are read at sign-in or on demand:
// none of them may go stale.
func cacheable(key string) bool {
	return key != keyEntry && key != "caldav.subscriptions" && key != "http-password"
}

// cached serves a durable cache entry younger than storeCacheFor.
func (s *imapMetadataStore) cached(key string) ([]byte, bool) {
	if s.cache == nil || !cacheable(key) {
		return nil, false
	}
	entry, ok := s.cache.get(s.login.Username(), key)
	if !ok || entry.Value == nil || time.Since(time.Unix(entry.At, 0)) >= storeCacheFor {
		return nil, false
	}
	return entry.Value, true
}

// prefetch asks for the hot keys together and keeps what the server returns; the requested key
// answers from it, and the rest serve the next page. A key whose generation moved while the
// fetch ran is not kept: a write crossed it.
func (s *imapMetadataStore) prefetch(ctx context.Context, key string, gens map[string]uint64) ([]byte, error) {
	entries, err := s.fetchMany(ctx, hotKeys, func(k string) bool { s.mu.Lock(); defer s.mu.Unlock(); return s.gens[k] == gens[k] })
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.prefetched = true
	if s.held == nil {
		s.held = map[string]heldEntry{}
	}
	for k, v := range entries {
		if s.gens[k] == gens[k] {
			s.held[k] = heldEntry{v, time.Now()}
		}
	}
	s.mu.Unlock()
	return entries[key], nil
}

func (s *imapMetadataStore) key(key string) string {
	return vendorRoot + "/" + key
}

// freshStore marks a context whose reads must ask the server, skipping the durable cache.
type freshStoreKey struct{}

func withFreshStore(ctx context.Context) context.Context {
	return context.WithValue(ctx, freshStoreKey{}, true)
}

func freshStore(ctx context.Context) bool {
	fresh, _ := ctx.Value(freshStoreKey{}).(bool)
	return fresh
}

// storeMemo holds one request's METADATA reads, so an entry is fetched once.
type storeMemo struct {
	mu      sync.Mutex
	entries map[memoKey][]byte
}

type memoKey struct {
	login *Login
	key   string
}

type storeMemoKey struct{}

func WithStoreMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, storeMemoKey{}, &storeMemo{entries: map[memoKey][]byte{}})
}

func memoOf(ctx context.Context) *storeMemo {
	m, _ := ctx.Value(storeMemoKey{}).(*storeMemo)
	return m
}

func (m *storeMemo) forget(login *Login, key string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.entries, memoKey{login, key})
	m.mu.Unlock()
}

func (s *imapMetadataStore) fetch(ctx context.Context, key string, keep func(string) bool) ([]byte, error) {
	entries, err := s.fetchMany(ctx, []string{key}, keep)
	if err != nil {
		return nil, err
	}
	v := entries[key]
	if v == nil {
		return nil, nil
	}
	return v, nil
}

// fetchMany asks for several entries in one GETMETADATA and keeps the fetched ones in the durable
// cache, so the next page does not ask the server again. keep decides whether a fetched entry may
// be cached: a fetch that crossed a write must not stamp the old value as fresh. A nil keep
// caches nothing.
func (s *imapMetadataStore) fetchMany(ctx context.Context, keys []string, keep func(string) bool) (map[string][]byte, error) {
	names := make([]string, len(keys))
	for i, key := range keys {
		names[i] = s.key(key)
	}
	var data map[string]*[]byte
	err := s.login.DoIMAPContext(ctx, RoundTripTimeout, func(c *imapclient.Client) error {
		got, err := c.GetMetadata("", names, nil).Wait()
		if err != nil {
			return err
		}
		data = got.Entries
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("alborz: failed to fetch IMAP store entries: %w", err)
	}
	out := make(map[string][]byte, len(keys))
	now := time.Now().Unix()
	for _, key := range keys {
		if v := data[s.key(key)]; v != nil {
			out[key] = *v
			if keep != nil && s.cache != nil && cacheable(key) {
				// keep is checked again inside put, under the cache lock, so a
				// write that crossed an invalidation cannot resurrect the entry.
				_ = s.cache.put(s.login.Username(), key, *v, now, func() bool { return keep(key) })
			}
		}
	}
	return out, nil
}

// storedEntry envelopes a value with the unix time it was written, so a later write can tell
// whether another program wrote between its read and its write.
type storedEntry struct {
	Updated int64           `json:"updated"`
	Value   json.RawMessage `json:"value"`
}

func wrapValue(v []byte, updated int64) ([]byte, error) {
	return json.Marshal(storedEntry{Updated: updated, Value: v})
}

// unwrapValue reads an envelope, which carries both an updated time and a value; an entry
// written before envelopes, or by another program, reads as itself, unwritten.
func unwrapValue(b []byte) (value []byte, updated int64) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return b, 0
	}
	value, hasValue := fields["value"]
	raw, hasUpdated := fields["updated"]
	if !hasValue || !hasUpdated {
		return b, 0
	}
	if err := json.Unmarshal(raw, &updated); err != nil {
		return b, 0
	}
	return value, updated
}

func (s *imapMetadataStore) Get(ctx context.Context, key string, out any) error {
	m := memoOf(ctx)
	var v []byte
	var memoised bool
	if m != nil {
		m.mu.Lock()
		v, memoised = m.entries[memoKey{s.login, key}]
		m.mu.Unlock()
	}
	if !memoised {
		var err error
		if v, err = s.read(ctx, key); err != nil {
			return err
		}
		if m != nil {
			m.mu.Lock()
			m.entries[memoKey{s.login, key}] = v
			m.mu.Unlock()
		}
	}
	if v == nil {
		return ErrNoStoreEntry
	}
	v, _ = unwrapValue(v)
	if err := json.Unmarshal(v, out); err != nil {
		// The account's own key is no setting: read as absent, a new one would be made over it.
		if key == keyEntry {
			return fmt.Errorf("%w: %v", ErrKeyUnread, err)
		}
		s.login.misread(key, err)
	}
	return nil
}

// errStoreContended means another program wrote the entry between Put's read and its write;
// the caller retries from the read so its change keeps the other one.
var errStoreContended = fmt.Errorf("alborz: IMAP store entry changed under the write")

// Put merges into the entry as the server holds it now and writes it under a unix timestamp.
// METADATA has no compare-and-set, so Put verifies after writing: if the entry does not carry
// the timestamp just written, another program wrote in between and the caller retries from the read.
func (s *imapMetadataStore) Put(ctx context.Context, key string, v any) error {
	// The pre-write fetch must not cache: the entry is about to be replaced, and a
	// concurrent read must not stamp the old value as fresh.
	was, err := s.fetch(ctx, key, nil)
	if err != nil {
		return err
	}
	was, _ = unwrapValue(was)
	b, err := record.Keep(was, v)
	if err != nil {
		return fmt.Errorf("alborz: failed to marshal IMAP store entry %q: %v", key, err)
	}
	updated := time.Now().Unix()
	b, err = wrapValue(b, updated)
	if err != nil {
		return fmt.Errorf("alborz: failed to marshal IMAP store entry %q: %v", key, err)
	}
	entries := map[string]*[]byte{s.key(key): &b}
	err = s.login.DoIMAPContext(ctx, RoundTripTimeout, func(c *imapclient.Client) error {
		return c.SetMetadata("", entries).Wait()
	})
	if err != nil {
		// The write may have landed despite the error; do not let any cache serve the
		// pre-write value.
		memoOf(ctx).forget(s.login, key)
		s.login.manager.forgetStored(s.login.username, key)
		if s.cache != nil {
			_ = s.cache.delete(s.login.Username(), key)
		}
		if _, ok := errors.AsType[*imap.Error](err); ok {
			return StoreRefusedError{err}
		}
		return fmt.Errorf("alborz: failed to put IMAP store entry %q: %w", key, err)
	}
	// Verify: the timestamp on the server must be the one just written. A different one, or none,
	// means another program wrote in between (the check is per second, so writes within the same
	// second as ours are not detected). The verify fetch caches nothing: a read that crossed
	// the write may still be in flight, and only the value verified here may be stamped fresh.
	now, err := s.fetch(ctx, key, nil)
	if err != nil {
		// The write may have landed; do not let any cache serve the pre-write value.
		memoOf(ctx).forget(s.login, key)
		s.login.manager.forgetStored(s.login.username, key)
		if s.cache != nil {
			_ = s.cache.delete(s.login.Username(), key)
		}
		return err
	}
	if _, seen := unwrapValue(now); seen != updated {
		memoOf(ctx).forget(s.login, key)
		s.login.manager.forgetStored(s.login.username, key)
		if s.cache != nil {
			_ = s.cache.delete(s.login.Username(), key)
		}
		return errStoreContended
	}
	memoOf(ctx).forget(s.login, key)
	s.login.manager.forgetStored(s.login.username, key)
	// Stamp the verified value only after the generation moved, and only if no
	// further write crossed since: a stale in-flight read's keep then fails.
	if s.cache != nil && cacheable(key) {
		s.mu.Lock()
		gen := s.gens[key]
		s.mu.Unlock()
		_ = s.cache.put(s.login.Username(), key, now, time.Now().Unix(), func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.gens[key] == gen
		})
	}
	return nil
}

// StoreRefusedError is an entry the settings store would not take, in the server's words.
type StoreRefusedError struct{ cause error }

func (err StoreRefusedError) Error() string { return err.cause.Error() }

func (err StoreRefusedError) Unwrap() error { return err.cause }

// vendorRoot is where RFC 5464 puts a vendor's private entries.
const vendorRoot = "/private/vendor/alborz"

func (s *imapMetadataStore) Entries(ctx context.Context) ([]string, error) {
	var names []string
	err := s.login.DoIMAPContext(ctx, RoundTripTimeout, func(c *imapclient.Client) error {
		options := &imapclient.GetMetadataOptions{Depth: imapclient.GetMetadataDepthInfinity}
		data, err := c.GetMetadata("", []string{vendorRoot}, options).Wait()
		if err != nil {
			return err
		}
		for name, value := range data.Entries {
			if value != nil {
				names = append(names, name)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("alborz: failed to list IMAP store entries: %w", err)
	}
	slices.Sort(names)
	return names, nil
}

// Forget keeps the account's own key, which is not a setting but what opens its data.
// The durable cache is purged whether or not any entry was found, so nothing deleted survives.
func (s *imapMetadataStore) Forget(ctx context.Context) error {
	names, err := s.Entries(ctx)
	if err != nil {
		return err
	}
	defer func() {
		for _, name := range names {
			memoOf(ctx).forget(s.login, strings.TrimPrefix(name, vendorRoot+"/"))
		}
		s.login.manager.forgetAllStored(s.login.username)
		if s.cache != nil {
			_ = s.cache.forget(s.login.Username())
		}
	}()
	names = slices.DeleteFunc(names, func(name string) bool { return name == s.key(keyEntry) })
	if len(names) == 0 {
		return nil
	}
	// A nil value is how RFC 5464 spells removal.
	entries := make(map[string]*[]byte, len(names))
	for _, name := range names {
		entries[name] = nil
	}
	err = s.login.DoIMAPContext(ctx, RoundTripTimeout, func(c *imapclient.Client) error {
		return c.SetMetadata("", entries).Wait()
	})
	if err != nil {
		return fmt.Errorf("alborz: failed to remove IMAP store entries: %w", err)
	}
	return nil
}

func (s *imapMetadataStore) OnServer() bool { return true }

type localStore struct {
	records *settingsRecords
	account string
	login   *Login
}

func (s localStore) Get(_ context.Context, key string, out any) error {
	if key == keyEntry {
		return s.records.ownKey(s.account, out)
	}
	err := s.records.Get(s.account, key, out)
	if err != nil && err != ErrNoStoreEntry {
		s.login.misread(key, err)
		return nil
	}
	return err
}

func (s localStore) Put(_ context.Context, key string, v any) error {
	if key == keyEntry {
		return s.records.apart.save(s.records.keyEntryKey(s.account), v)
	}
	return s.records.Put(s.account, key, v)
}

func (s localStore) Entries(context.Context) ([]string, error) { return s.records.Entries(s.account) }

func (s localStore) Forget(context.Context) error { return s.records.Forget(s.account) }

func (s localStore) OnServer() bool { return false }
