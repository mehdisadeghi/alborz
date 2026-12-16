package web_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	. "git.mehdix.org/alborz/internal/alborztest"
)

func turnOn(t *testing.T, c *Client, sub url.Values, account ...string) {
	t.Helper()
	user := User
	if len(account) > 0 {
		user = account[0]
	}
	resp := c.Post(t, "settings.notifications.create", sub, url.Values{"account": {user}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("turning notifications on: %s\n%s", resp.Status, NoticeBar(resp.Text))
	}
}

var deviceRow = regexp.MustCompile(`(?s)<div class="list-item">.*?</form>`)

func devices(t *testing.T, c *Client) []string {
	t.Helper()
	return accountDevices(t, c, User)
}

// accountDevices are the account's rows of browsers with notifications, from the merged page.
func accountDevices(t *testing.T, c *Client, account string) []string {
	t.Helper()
	page := c.Page(t, "settings.notifications")
	if !strings.Contains(page, `name="account" value="`+account+`"`) {
		t.Fatalf("no notification controls for %s", account)
	}
	var rows []string
	for _, row := range deviceRow.FindAllString(page, -1) {
		if strings.Contains(row, `name="account" value="`+account+`"`) && strings.Contains(row, `name="device"`) {
			rows = append(rows, row)
		}
	}
	return rows
}

func TestOtherNotificationBrowserOffKeepsCurrentAndOtherAccount(t *testing.T) {
	push := PushServer(t)
	a := Alborz(t)
	here, there := a.SignIn(t, User), a.SignIn(t, User)
	here.SignIn(t, User2)
	there.SignIn(t, User2)
	current, remote := push.Subscribe(t), push.Subscribe(t)
	for _, account := range []string{User, User2} {
		turnOn(t, here, current, account)
		turnOn(t, there, remote, account)
	}
	hereID, thereID := sessionID(t, a, here), sessionID(t, a, there)
	remoteID := ""
	devs, err := a.Server.Pushes.Devices(User)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devs {
		if d.Session == thereID {
			remoteID = a.Server.Pushes.ID(d)
		}
	}
	if remoteID == "" {
		t.Fatalf("the remote browser's device is not stored for %s", User)
	}
	if resp := here.Post(t, "settings.notifications.off", url.Values{"account": {User}, "device": {remoteID}}); resp.StatusCode != http.StatusFound {
		t.Fatalf("turning the remote browser off: %s", resp.Status)
	}
	devs, err = a.Server.Pushes.Devices(User)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 1 || devs[0].Session != hereID {
		t.Fatalf("turning the remote browser off left %d devices of %s", len(devs), User)
	}
	if others, err := a.Server.Pushes.Devices(User2); err != nil {
		t.Fatal(err)
	} else if len(others) != 2 {
		t.Fatalf("turning one account's remote browser off changed the other account: %d devices", len(others))
	}
}

// sessionID is the browser's session, as its cookie carries it.
func sessionID(t *testing.T, a *App, c *Client) string {
	t.Helper()
	u, err := url.Parse(a.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, ck := range c.HTTP.Jar.Cookies(u) {
		if ck.Name == "alborz_session" {
			id, _, _ := strings.Cut(ck.Value, ".")
			return id
		}
	}
	t.Fatal("the browser holds no session cookie")
	return ""
}

// One page controls every account; sharing a browser subscription does not couple their on/off state.
func TestNotificationsArePerAccount(t *testing.T) {
	push := PushServer(t)
	a := Alborz(t)
	c := a.SignIn(t, User)
	c.SignIn(t, User2)
	sub := push.Subscribe(t)
	for _, account := range []string{User, User2} {
		sub.Set("account", account)
		if resp := c.Post(t, "settings.notifications.create", sub); resp.StatusCode != http.StatusFound {
			t.Fatalf("turning on for %s: %s", account, resp.Status)
		}
	}
	rows := accountDevices(t, c, User)
	if len(rows) != 1 || len(accountDevices(t, c, User2)) != 1 {
		t.Fatal("each account should have this browser's device")
	}
	id := regexp.MustCompile(`name="device" value="([^"]+)"`).FindStringSubmatch(rows[0])[1]
	resp := c.Post(t, "settings.notifications.off", url.Values{"account": {User}, "device": {id}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("turning one account off: %s", resp.Status)
	}
	if len(accountDevices(t, c, User)) != 0 || len(accountDevices(t, c, User2)) != 1 {
		t.Fatal("turning one account off changed the other's subscription")
	}
	sub.Set("account", "outsider@test.localdomain")
	resp = c.Post(t, "settings.notifications.create", sub)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("subscribing an account not signed in: %s", resp.Status)
	}
}

// Each browser is a row of its own and the one asking is marked; signing a browser out, or turning
// one off, takes its row away.
func TestNotificationsTurnOnAndOff(t *testing.T) {
	push := PushServer(t)
	a := Alborz(t)
	here, there := a.SignIn(t, User), a.SignIn(t, User)
	turnOn(t, here, push.Subscribe(t))
	turnOn(t, there, push.Subscribe(t))

	rows := devices(t, here)
	if len(rows) != 2 {
		t.Fatalf("%d rows, want 2", len(rows))
	}
	marked := 0
	for _, row := range rows {
		if Says(t, row, "notifications.enabled") {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("%d rows marked as this browser, want 1:\n%s", marked, rows)
	}

	if resp := there.Post(t, "auth.logout", nil); resp.StatusCode != http.StatusFound {
		t.Fatalf("signing out: %s", resp.Status)
	}
	rows = devices(t, here)
	if len(rows) != 1 || !Says(t, rows[0], "notifications.enabled") {
		t.Fatalf("after the other browser signed out, the rows are %v; its device should be gone", rows)
	}
	id := regexp.MustCompile(`name="device" value="([^"]+)"`).FindStringSubmatch(rows[0])[1]
	resp := here.Post(t, "settings.notifications.off", url.Values{"device": {id}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("turning off: %s", resp.Status)
	}
	if rows := devices(t, here); len(rows) != 0 {
		t.Fatalf("after turning it off: %v", rows)
	}
}

// Turning this browser off also removes endpoints left behind by a subscription rotation.
func TestTurningOffCurrentBrowserRemovesAllItsSubscriptions(t *testing.T) {
	push := PushServer(t)
	a := Alborz(t)
	here, there := a.SignIn(t, User), a.SignIn(t, User)
	// An old endpoint can remain if the browser rotated it without delivering a renewal.
	turnOn(t, here, push.Subscribe(t))
	turnOn(t, here, push.Subscribe(t))
	turnOn(t, there, push.Subscribe(t))
	var id string
	for _, row := range devices(t, here) {
		if Says(t, row, "notifications.enabled") {
			id = regexp.MustCompile(`name="device" value="([^"]+)"`).FindStringSubmatch(row)[1]
			break
		}
	}
	if id == "" {
		t.Fatal("no current browser to turn off")
	}
	resp := here.Post(t, "settings.notifications.off", url.Values{"account": {User}, "device": {id}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("turning this browser off: %s", resp.Status)
	}
	rows := devices(t, here)
	if len(rows) != 1 || Says(t, rows[0], "notifications.enabled") {
		t.Fatalf("turning off should leave only the other browser: %v", rows)
	}
}

// A form without a script carries no subscription, and one that is not a sound subscription is refused;
// neither is kept.
func TestNotificationsRefuseWhatIsNotASubscription(t *testing.T) {
	push := PushServer(t)
	a := Alborz(t)
	c := a.SignIn(t, User)
	resp := c.Post(t, "settings.notifications.create", url.Values{})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("without a script: %s\n%s", resp.Status, NoticeBar(resp.Text))
	}
	plain := push.Subscribe(t)
	plain.Set("endpoint", strings.Replace(plain.Get("endpoint"), "https:", "http:", 1))
	resp = c.Post(t, "settings.notifications.create", plain)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("a plain http endpoint: %s\n%s", resp.Status, NoticeBar(resp.Text))
	}
	if rows := devices(t, c); len(rows) != 0 {
		t.Fatalf("a refused subscription was kept: %v", rows)
	}
}

// The browsers subscribed to the instance's key accept no other, so a restart keeps it.
func TestPushKeyOutlivesARestart(t *testing.T) {
	dir := t.TempDir()
	key := regexp.MustCompile(`id="push-settings" data-key="([^"]+)"`)
	a := Alborz(t, DataDir(dir))
	before := key.FindStringSubmatch(a.SignIn(t, User).Page(t, "settings.notifications"))
	a.Close()
	after := key.FindStringSubmatch(Alborz(t, DataDir(dir)).SignIn(t, User).Page(t, "settings.notifications"))
	if before == nil || after == nil || before[1] != after[1] {
		t.Fatalf("the push key changed over a restart: %v, %v", before, after)
	}
}

// A subscription the push service replaced takes the old one's place in every account of the browser
// that had it, and not in one signed in elsewhere.
func TestARenewedSubscriptionReplacesTheOld(t *testing.T) {
	push := PushServer(t)
	a := Alborz(t)
	here := a.SignIn(t, User)
	here.SignIn(t, User2)
	old := push.Subscribe(t)
	turnOn(t, here, old)
	resp := here.Post(t, "settings.notifications.create", old, url.Values{"account": {User2}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("turning on for the second account: %s", resp.Status)
	}
	turnOn(t, a.SignIn(t, User2), push.Subscribe(t), User2)
	before := devices(t, here)
	second := func() []string {
		return accountDevices(t, here, User2)
	}
	beforeSecond := second()

	renewed := push.Subscribe(t)
	renewed.Set("old", old.Get("endpoint"))
	if resp := here.Post(t, "settings.notifications.create", renewed); resp.StatusCode != http.StatusFound {
		t.Fatalf("renewing: %s", resp.Status)
	}
	after := devices(t, here)
	if len(before) != 1 || len(after) != 1 || after[0] == before[0] {
		t.Fatalf("before %d rows, after %d; the row should be replaced, not added:\n%v\n%v", len(before), len(after), before, after)
	}
	if !Says(t, after[0], "notifications.enabled") {
		t.Fatalf("the renewed row is not this browser's: %s", after[0])
	}
	afterSecond := second()
	if len(beforeSecond) != 2 || len(afterSecond) != 2 {
		t.Fatalf("the second account lists %d then %d devices, want this browser's and the other's", len(beforeSecond), len(afterSecond))
	}
	if afterSecond[0] == beforeSecond[0] && afterSecond[1] == beforeSecond[1] {
		t.Fatal("the second account's device was not renewed")
	}
}
