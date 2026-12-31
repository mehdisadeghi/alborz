/* global CONFIG */
// The server writes CONFIG above this file, so a new version changes the worker's bytes.
const {
	version: VERSION, shell: SHELL,
	// Where signing in or out is posted, and the sign-in page; where the shell's files are.
	signings: SIGNINGS, signIn: SIGN_IN, assets: ASSETS, icon: ICON,
	// The key pushes are signed with, and where a replaced subscription is posted.
	pushKey: PUSH_KEY, renew: RENEW,
	// The shell a page was built for; a saved page of another would land under a head that cannot style it.
	shellHeader: SHELL_HEADER,
} = CONFIG;
const CACHE = "alborz-shell-" + VERSION;
const PAGES = "alborz-pages";
const PAGES_MAX = 200;
const PAGES_DAYS = 7;
// How long the network is given before a saved copy answers. A phone on
// a dead connection does not fail a request, it lets it hang.
const NETWORK_WAIT = 5000;
const SAVED_AT = "X-Alborz-Saved";
// What the server sends as a file rather than a page, as patterns of paths.
const DOWNLOADS = CONFIG.downloads.map(pattern => new RegExp(pattern));

self.addEventListener("install", event => {
	event.waitUntil(caches.open(CACHE).then(cache => cache.addAll(SHELL)).then(() => self.skipWaiting()));
});

// A new version of the shell means a new cache name; the old ones go,
// so a stale stylesheet cannot outlive a deploy. The pages stay: they
// belong to the reader, not to a version.
self.addEventListener("activate", event => {
	event.waitUntil(caches.keys().then(names =>
		Promise.all(names.filter(name => name !== CACHE && name !== PAGES).map(name => caches.delete(name)))
	).then(() => self.clients.claim()));
});

// What each page's last request met: "offline" a request that failed,
// "slow" one given up on, nothing an answer. The worker says which, since a
// server that takes its time is not a connection that is gone. Pages ask
// when they load and are told when it changes, so the notice that says
// "offline" is never a guess made from the radio's state; and it is per
// page, since another tab's late answer says nothing of what this one shows.
const met = new Map();
const word = client => ({ alborzOffline: met.has(client), alborzSlow: met.get(client) === "slow" });
const tell = async (client, state) => {
	if (state === (met.get(client) || "")) {
		return;
	}
	if (state) {
		met.set(client, state);
	} else {
		met.delete(client);
	}
	const page = await self.clients.get(client);
	if (page) {
		page.postMessage(word(client));
	}
};
self.addEventListener("message", event => {
	if (event.data === "alborz-offline?" && event.source) {
		event.source.postMessage(word(event.source.id));
	}
});

// A fragment and the page it belongs to share a URL and differ in what
// htmx asked for, so the target is part of the key. A boosted click and
// a reload ask for the same document, and share one.
const pageKey = request => {
	const url = new URL(request.url);
	const target = request.headers.get("HX-Target");
	if (target) {
		url.searchParams.set("__hx-target", target);
	}
	return url.href;
};

const savePage = async (key, response) => {
	const headers = new Headers(response.headers);
	headers.set(SAVED_AT, String(Date.now()));
	const cache = await caches.open(PAGES);
	await cache.put(key, new Response(await response.blob(), { status: response.status, headers }));
	const keys = await cache.keys();
	await Promise.all(keys.slice(0, Math.max(0, keys.length - PAGES_MAX)).map(old => cache.delete(old)));
};

const savedPage = async key => {
	const cache = await caches.open(PAGES);
	const saved = await cache.match(key);
	if (saved && Date.now() - Number(saved.headers.get(SAVED_AT)) > PAGES_DAYS * 86400000) {
		await cache.delete(key);
		return undefined;
	}
	if (saved && saved.headers.get(SHELL_HEADER) !== VERSION) {
		await cache.delete(key);
		return undefined;
	}
	return saved;
};

// The network first, bounded when there is something to fall back on;
// what it answers is kept when it is a page. Any answer at all means
// the server is there, whatever its status.
const page = async (event, ask) => {
	// A navigation's answer is the page it opens, not the one it leaves.
	const client = event.resultingClientId || event.clientId;
	const key = pageKey(event.request);
	const patience = new AbortController();
	let waiting = true, timer = 0;
	// Cache storage can be slow on a phone. Start the network immediately; a live
	// answer never waits for the offline copy. Both promises get handlers at once.
	const network = Promise.resolve().then(() => ask(patience.signal));
	const saved = savedPage(key).then(copy => {
		// A search waits for the server's index, regardless of a saved copy.
		if (waiting && copy && !new URL(event.request.url).searchParams.has("query")) {
			timer = setTimeout(() => patience.abort(), NETWORK_WAIT);
		}
		return copy;
	}, () => undefined);
	try {
		const answer = await network;
		waiting = false;
		clearTimeout(timer);
		tell(client, "");
		// Not the sign-in page: it is what a purge leaves behind, and
		// offline it would answer for the page the reader asked for.
		// Nor the pages of a session that locks: what is saved is read
		// offline with no server to ask for the passkey, so such a session
		// keeps nothing, and what it kept before it had a lock goes.
		if ((answer.headers.get("Cache-Control") || "").includes("no-store")) {
			event.waitUntil(caches.delete(PAGES));
		} else if (answer.ok && new URL(event.request.url).pathname !== SIGN_IN &&
			(answer.headers.get("Content-Type") || "").startsWith("text/html")) {
			event.waitUntil(savePage(key, answer.clone()));
		}
		return answer;
	} catch (failure) {
		waiting = false;
		clearTimeout(timer);
		tell(client, patience.signal.aborted ? "slow" : "offline");
		const copy = await saved;
		if (copy) {
			return copy;
		}
		throw failure;
	}
};

// A push says only what the server rendered for this browser (ADR 74); a click brings the app to its page.
self.addEventListener("push", event => {
	const note = event.data.json();
	const actions = note.actions || [];
	const shown = [self.registration.showNotification(note.title, { body: note.body, tag: note.tag, icon: ICON,
		actions: actions.map(({ action, title }) => ({ action, title })), data: { url: note.url, actions } })];
	if (note.badge && self.navigator.setAppBadge) {
		shown.push(self.navigator.setAppBadge().catch(() => {}));
	}
	event.waitUntil(Promise.all(shown));
});

// A push service may replace a subscription; the server swaps it in for every account of this browser
// that had the old one. A browser that does not name the old one is turned on again by hand.
self.addEventListener("pushsubscriptionchange", event => {
	const old = event.oldSubscription;
	if (!old) {
		return;
	}
	const renewed = event.newSubscription ? Promise.resolve(event.newSubscription) :
		self.registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: PUSH_KEY });
	event.waitUntil(renewed.then(sub => {
		const json = sub.toJSON();
		const form = new URLSearchParams({ old: old.endpoint, endpoint: json.endpoint, p256dh: json.keys.p256dh, auth: json.keys.auth });
		return fetch(RENEW, { method: "POST", body: form, credentials: "same-origin", redirect: "manual",
			headers: { "Alborz-Unasked": "1" } });
	}));
});

const openNotification = async url => {
	if (new URL(url, self.location.origin).origin !== self.location.origin) { return; }
	url = new URL(url, self.location.origin).href;
	return self.clients.matchAll({ type: "window", includeUncontrolled: true }).then(windows => {
		const open = windows.find(w => new URL(w.url).origin === self.location.origin);
		if (!open) {
			return self.clients.openWindow(url);
		}
		return open.focus().then(w => w.navigate(url));
	});
};

self.addEventListener("notificationclick", event => {
	event.notification.close();
	const data = event.notification.data;
	event.waitUntil((async () => {
		const action = (data.actions || []).find(action => action.action === event.action);
		if (action && new URL(action.url, self.location.origin).origin === self.location.origin) {
			try {
				const response = await fetch(action.url, { method: "POST", credentials: "same-origin", redirect: "manual",
					headers: { "Alborz-Notification": "1" }, body: new URLSearchParams({ action: action.action }) });
				if (response.status === 204) { return; }
			} catch { /* Opening the message lets the reader retry after a lost connection. */ }
		}
		// A locked or signed-out session opens this exact message after authentication.
		return openNotification(data.url);
	})());
});

self.addEventListener("fetch", event => {
	const request = event.request;
	const url = new URL(request.url);
	if (url.origin !== self.location.origin) {
		return;
	}
	// Signing in or out ends what was saved: the pages were one
	// reader's, and the next one at this browser may be another. The
	// page of browsers signed in is among them because it signs this
	// one out too, and a POST's answer is a redirect the worker cannot
	// read to tell which browser it was.
	if (request.method === "POST" && SIGNINGS.includes(url.pathname)) {
		event.waitUntil(caches.delete(PAGES));
		return;
	}
	if (request.method !== "GET") {
		// A mutation changes a list; the saved copy of it is stale and must not
		// answer an offline reload with the state it was saved in.
		event.waitUntil(caches.delete(PAGES));
		return;
	}
	// The shell is stamped with a digest, so a hit is the right file by
	// construction and a miss fetches and keeps the new one.
	if (url.pathname.startsWith(ASSETS)) {
		event.respondWith(caches.match(request).then(hit => hit || fetch(request).then(answer => {
			if (answer.ok) {
				const copy = answer.clone();
				caches.open(CACHE).then(cache => cache.put(request, copy));
			}
			return answer;
		})));
		return;
	}
	// Never from the browser's own store: pages carry no cache headers,
	// so a heuristically fresh copy would answer a reload with
	// yesterday's page - which in an installed window, where there is
	// no address bar to force the issue, looks like an application that
	// cannot be updated.
	// A download is a navigation the browser ends by saving a file, and
	// a worker in the middle of one leaves an installed window loading
	// for ever: nothing is shown, nothing is saved. These answer as
	// themselves, straight from the network.
	if (DOWNLOADS.some(pattern => pattern.test(url.pathname))) {
		return;
	}
	if (request.mode === "navigate") {
		// redirect manual, not follow: a response a worker followed
		// cannot be handed back for a navigation, and most of alborz's
		// pages answer a redirect - a post that lands, a URL made
		// canonical. Manual hands the browser the redirect itself and
		// it navigates again, through here, fresh.
		event.respondWith(
			// A page never saved fails as any page does offline: the
			// browser says so in its own words.
			page(event, signal => fetch(request.url, { cache: "reload", credentials: "same-origin", redirect: "manual", signal }))
		);
		return;
	}
	// What htmx asks for: a boosted page or a fragment of one. The
	// event stream and downloads are neither, and pass untouched. So
	// does a search: a page that gives one up aborts its fetch, and
	// only the browser's own fetch carries that to the server, which
	// then stops searching; a worker's fetch never learns of it.
	if (request.headers.get("HX-Request") === "true" && !url.searchParams.has("query")) {
		event.respondWith(page(event, signal => fetch(request, { signal })));
	}
});
