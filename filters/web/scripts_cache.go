package web

import (
	"sync"
	"time"

	"git.mehdix.org/alborz"
	"git.mehdix.org/alborz/web"
)

// Script lists change rarely, and every visit used to ask ManageSieve for
// each account. The raw list is held for scriptsCacheFor; the explanations
// are rebuilt per request, since they follow the page's language.
const scriptsCacheFor = 5 * time.Minute

type scriptsEntry struct {
	at         time.Time
	scripts    []alborz.SieveScript
	software   string
	extensions []Extension
}

var scriptsCache struct {
	sync.Mutex
	byAccount  map[string]scriptsEntry
	refreshing map[string]bool
}

// cachedScripts reports a held list for the account, and whether it is
// still fresh. A stale list still answers, so a visit never waits on a
// slow ManageSieve dial; it is refreshed in the background instead.
func cachedScripts(username string) (scriptsEntry, bool) {
	scriptsCache.Lock()
	defer scriptsCache.Unlock()
	e, ok := scriptsCache.byAccount[username]
	return e, ok && time.Since(e.at) < scriptsCacheFor
}

// heldScripts reports whether any list, fresh or stale, is held.
func heldScripts(username string) (scriptsEntry, bool) {
	scriptsCache.Lock()
	defer scriptsCache.Unlock()
	e, ok := scriptsCache.byAccount[username]
	return e, ok
}

func rememberScripts(username string, e scriptsEntry) {
	scriptsCache.Lock()
	defer scriptsCache.Unlock()
	if scriptsCache.byAccount == nil {
		scriptsCache.byAccount = map[string]scriptsEntry{}
	}
	e.at = time.Now()
	scriptsCache.byAccount[username] = e
}

// sieveWrite runs a ManageSieve write and drops the account's held script
// list when it lands, so the next list asks the server again.
func sieveWrite(ctx *web.Context, f func(alborz.SieveClient) error) error {
	err := ctx.DoSieve(f)
	if err == nil {
		forgetScripts(ctx.Login.Username())
	}
	return err
}

// forgetScripts drops an account's held script list, after a write that may
// have changed it.
func forgetScripts(username string) {
	scriptsCache.Lock()
	defer scriptsCache.Unlock()
	delete(scriptsCache.byAccount, username)
}

// listScripts answers an account's script list from the cache, or asks
// ManageSieve and holds the answer. Errors are not held. A stale list
// answers at once and is refreshed in the background.
func listScripts(login *alborz.Login, server string) (AccountFilters, error) {
	group := AccountFilters{Account: login.Username(), Server: server}
	if e, fresh := cachedScripts(login.Username()); fresh {
		group.Scripts, group.Software, group.Extensions = e.scripts, e.software, e.extensions
		return group, nil
	}
	if e, ok := heldScripts(login.Username()); ok {
		group.Scripts, group.Software, group.Extensions = e.scripts, e.software, e.extensions
		refreshScripts(login, server)
		return group, nil
	}
	return askScripts(login, server)
}

// askScripts asks ManageSieve for the list and holds the answer.
func askScripts(login *alborz.Login, server string) (AccountFilters, error) {
	group := AccountFilters{Account: login.Username(), Server: server}
	err := login.DoSieve(func(c alborz.SieveClient) error {
		var err error
		group.Scripts, err = c.ListScripts()
		if err != nil {
			return err
		}
		group.Software = c.Implementation()
		group.Extensions = describe(c.Extensions())
		return nil
	})
	if err != nil {
		return group, err
	}
	rememberScripts(login.Username(), scriptsEntry{scripts: group.Scripts, software: group.Software, extensions: group.Extensions})
	return group, nil
}

// refreshScripts re-asks for a stale list off the request's path, once
// per account at a time.
func refreshScripts(login *alborz.Login, server string) {
	scriptsCache.Lock()
	if scriptsCache.refreshing == nil {
		scriptsCache.refreshing = map[string]bool{}
	}
	if scriptsCache.refreshing[login.Username()] {
		scriptsCache.Unlock()
		return
	}
	scriptsCache.refreshing[login.Username()] = true
	scriptsCache.Unlock()
	go func() {
		defer func() {
			scriptsCache.Lock()
			delete(scriptsCache.refreshing, login.Username())
			scriptsCache.Unlock()
		}()
		_, _ = askScripts(login, server)
	}()
}

// explain fills a group's explanations from its extensions, in the page's language.
func explain(ctx *web.Context, group *AccountFilters) {
	for _, e := range group.Extensions {
		if e.Hint != "" {
			group.Explained = append(group.Explained, web.Explained{Term: e.Name, Hint: ctx.T(e.Hint)})
		}
	}
}
