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
	byAccount map[string]scriptsEntry
}

func cachedScripts(username string) (scriptsEntry, bool) {
	scriptsCache.Lock()
	defer scriptsCache.Unlock()
	e, ok := scriptsCache.byAccount[username]
	return e, ok && time.Since(e.at) < scriptsCacheFor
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
// ManageSieve and holds the answer. Errors are not held.
func listScripts(login *alborz.Login, server string) (AccountFilters, error) {
	group := AccountFilters{Account: login.Username(), Server: server}
	if e, ok := cachedScripts(login.Username()); ok {
		group.Scripts, group.Software, group.Extensions = e.scripts, e.software, e.extensions
		return group, nil
	}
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

// explain fills a group's explanations from its extensions, in the page's language.
func explain(ctx *web.Context, group *AccountFilters) {
	for _, e := range group.Extensions {
		if e.Hint != "" {
			group.Explained = append(group.Explained, web.Explained{Term: e.Name, Hint: ctx.T(e.Hint)})
		}
	}
}
