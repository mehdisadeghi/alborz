package web

import (
	"testing"
	"time"
)

func TestScriptsCacheServesFreshAndDropsOnForget(t *testing.T) {
	forgetScripts("cache-test@example.org")
	rememberScripts("cache-test@example.org", scriptsEntry{scripts: nil, software: "sieve"})
	if _, ok := cachedScripts("cache-test@example.org"); !ok {
		t.Fatal("fresh entry not served")
	}
	forgetScripts("cache-test@example.org")
	if _, ok := cachedScripts("cache-test@example.org"); ok {
		t.Fatal("forgotten entry still served")
	}
	scriptsCache.Lock()
	scriptsCache.byAccount["cache-test@example.org"] = scriptsEntry{at: time.Now().Add(-scriptsCacheFor - time.Second)}
	scriptsCache.Unlock()
	if _, ok := cachedScripts("cache-test@example.org"); ok {
		t.Fatal("stale entry served")
	}
	forgetScripts("cache-test@example.org")
}
