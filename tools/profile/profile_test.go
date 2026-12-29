//go:build profile && unix

// Package profile measures where the milliseconds of an alborz page go: the
// Server-Timing spans alborz reports (web/timing.go), the browser's navigation
// and resource timing, CDP performance metrics, htmx click navigations across
// the app, and a CPU profile and trace of a run. It serves isolated fixtures
// from internal/alborztest, never live data.
//
//	go test -tags profile -run TestProfile -count=1 -v -timeout 20m ./tools/profile
package profile_test

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	imap "github.com/emersion/go-imap/v2"

	. "git.mehdix.org/alborz/internal/alborztest"
)

var (
	chrome   = flag.String("chrome", "", "Chrome or chromium binary; default: found on PATH")
	port     = flag.Int("port", 9241, "Chrome's remote debugging port")
	out      = flag.String("out", filepath.Join(os.TempDir(), "alborz-profile"), "directory for the trace and CPU profile")
	messages = flag.Int("messages", 60, "inbox messages to seed")
)

func TestProfile(t *testing.T) {
	// Fixtures, as tools/preview seeds them: DAV collections and a populated inbox.
	d := DAV(t, Calendar(DAVHome+"work/", "Work"), Book(DAVBooks+"team/", "Team"))
	a, c := SignedIn(t, User, WithDAV(d), WithSieve(Sieve(t)))
	calendar, tasks, journal, book := c.CreateCalendar(t, "Plans", ""), c.CreateCalendar(t, "Tasks", "tasks"), c.CreateCalendar(t, "Journal", "journal"), c.CreateBook(t, "People")
	today := time.Now().UTC()
	a.Put(t, calendar+"record.ics", "text/calendar", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VEVENT\r\nUID:event\r\nDTSTAMP:20261027T080000Z\r\nDTSTART:"+today.Format("20060102")+"T120000Z\r\nDTEND:"+today.Format("20060102")+"T130000Z\r\nRRULE:FREQ=WEEKLY\r\nSUMMARY:Review a long product design proposal\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	for i := range 6 {
		a.Put(t, tasks+fmt.Sprintf("t%d.ics", i), "text/calendar", fmt.Sprintf("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VTODO\r\nUID:task%d\r\nDTSTAMP:20261027T080000Z\r\nCREATED:20261020T080000Z\r\nSUMMARY:Review a very long product design proposal with many words in its summary number %d\r\nDUE;VALUE=DATE:20261028\r\nEND:VTODO\r\nEND:VCALENDAR\r\n", i, i))
	}
	a.Put(t, journal+"record.ics", "text/calendar", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\nBEGIN:VJOURNAL\r\nUID:journal\r\nDTSTAMP:20261027T080000Z\r\nDTSTART;VALUE=DATE:20261027\r\nSUMMARY:Review a long product design proposal\r\nDESCRIPTION:Some text\r\nEND:VJOURNAL\r\nEND:VCALENDAR\r\n")
	a.Put(t, book+"record.vcf", "text/vcard", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:contact\r\nFN:Alex Product Design Example\r\nN:Example;Alex;;;\r\nEMAIL:alex@example.org\r\nTEL:+49 123456789\r\nEND:VCARD\r\n")
	inbox := func(i int) string {
		return fmt.Sprintf("From: Sender %d <s%d@example.org>\r\nTo: <%s>\r\nSubject: Proposal review number %d with a long subject line for the listing to work on\r\nDate: Mon, 02 Nov 2026 09:%02d:00 +0000\r\nMessage-ID: <m%d@test>\r\nContent-Type: text/plain\r\n\r\nHere is the proposal for review number %d. It has a body long enough for the reader page to have something to render.\r\n", i, i, User, i%60, i, i, i)
	}
	var uid imap.UID
	for i := range *messages {
		uid = a.IMAP.Append(t, "INBOX", inbox(i))
	}

	routes := []struct{ name, path string }{
		{"mail", a.Path("mail.mailbox", "INBOX")},
		{"calendar", a.Path("calendar.month")},
		{"tasks", a.Path("calendar.tasks")},
		{"journal", a.Path("calendar.journal")},
		{"contacts", a.Path("contacts.list")},
		{"message", a.Path("mail.message", "INBOX", uid)},
		{"search", a.Path("mail.search", url.Values{"query": {"proposal"}})},
	}

	b := startChrome(t)
	b.base = a.URL
	cookie := c.Cookie("alborz_session")
	tab := b.open(t)
	cdp := tab.cdp
	cdp.call(t, "Network.enable", nil)
	cdp.call(t, "Performance.enable", nil)
	signIn(t, cdp, a.URL, cookie)

	// Full-page navigations: server spans over HTTP, browser timing in Chrome.
	var spans map[string]map[string]float64 = map[string]map[string]float64{}
	var pages []pageMetrics
	for _, r := range routes {
		req, err := http.NewRequest(http.MethodGet, a.URL+r.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(cookie)
		resp, err := http.DefaultClient.Do(req)
		spans[r.name] = parseTiming(resp.Header.Get("Server-Timing"))
		t.Logf("server-timing %s: %s", r.name, resp.Header.Get("Server-Timing"))
		resp.Body.Close()
		pages = append(pages, b.load(t, cdp, r.path))
		pages[len(pages)-1].Name = r.name
	}

	// htmx click navigations across the app.
	htmx := b.clicks(t, cdp, a, routes)

	// A CPU profile and a trace of a short run of loads.
	prof, trace := b.profileRun(t, cdp, routes)

	report(t, routes, spans, pages, htmx, prof, trace)
}

type pageMetrics struct {
	Name           string
	TTFB           float64
	ResponseEnd    float64
	DomInteractive float64
	LoadEventEnd   float64
	FCP            float64
	Resources      int
	Transfer       int64
	Encoded        int64
	ByType         map[string][2]int64 // count, bytes
	ScriptDur      float64
	LayoutDur      float64
	RecalcDur      float64
	TaskDur        float64
	Nodes          float64
	Heap           float64
}

func (p pageMetrics) dom() float64      { return p.DomInteractive - p.ResponseEnd }
func (p pageMetrics) tail() float64     { return p.LoadEventEnd - p.DomInteractive }
func (p pageMetrics) download() float64 { return p.ResponseEnd - p.TTFB }

// load navigates the tab to path and collects the browser's timing of it.
func (b browser) load(t *testing.T, cdp *devtools, path string) pageMetrics {
	cdp.call(t, "Page.navigate", map[string]any{"url": b.base + path})
	ready(t, cdp, `document.readyState === "complete" && !!document.querySelector("main")`, 100)
	time.Sleep(300 * time.Millisecond)
	var m pageMetrics
	var r struct {
		Result struct{ Value pageMetrics }
	}
	cdp.result(t, "Runtime.evaluate", map[string]any{"expression": `(() => {
		const nav = performance.getEntriesByType("navigation")[0] || {};
		const paints = performance.getEntriesByType("paint");
		const fcp = (paints.find(p => p.name === "first-contentful-paint") || {}).startTime || 0;
		const res = performance.getEntriesByType("resource");
		const byType = {};
		let transfer = 0, encoded = 0;
		for (const r of res) {
			transfer += r.transferSize || 0; encoded += r.encodedBodySize || 0;
			const e = byType[r.initiatorType] || [0, 0];
			e[0]++; e[1] += r.encodedBodySize || 0;
			byType[r.initiatorType] = e;
		}
		return {ttfb: nav.responseStart, responseEnd: nav.responseEnd, domInteractive: nav.domInteractive,
			loadEventEnd: nav.loadEventEnd, fcp, resources: res.length, transfer, encoded, byType};
	})()`, "returnByValue": true}, &r)
	m = r.Result.Value
	var met struct {
		Metrics []struct {
			Name  string
			Value float64
		}
	}
	cdp.result(t, "Performance.getMetrics", nil, &met)
	for _, x := range met.Metrics {
		switch x.Name {
		case "ScriptDuration":
			m.ScriptDur = x.Value * 1000
		case "LayoutDuration":
			m.LayoutDur = x.Value * 1000
		case "RecalcStyleDuration":
			m.RecalcDur = x.Value * 1000
		case "TaskDuration":
			m.TaskDur = x.Value * 1000
		case "Nodes":
			m.Nodes = x.Value
		case "JSHeapUsedSize":
			m.Heap = x.Value
		}
	}
	return m
}

// clicks drives htmx navigations by clicking real links, and times each swap.
func (b browser) clicks(t *testing.T, cdp *devtools, a *App, routes []struct{ name, path string }) []clickMetric {
	byName := map[string]string{}
	for _, r := range routes {
		byName[r.name] = r.path
	}
	cdp.call(t, "Page.navigate", map[string]any{"url": b.base + byName["mail"]})
	ready(t, cdp, `document.readyState === "complete" && !!document.querySelector("main")`, 100)
	steps := []struct {
		name, selector string
	}{
		{"message open", `main a[href^="` + byName["message"] + `"]`},
		{"mail back", `#prime-nav a[href^="` + byName["mail"] + `"]`},
		{"calendar", `#prime-nav a[href^="` + byName["calendar"] + `"]`},
		{"contacts", `#prime-nav a[href^="` + byName["contacts"] + `"]`},
		{"tasks", `#prime-nav a[href^="` + byName["tasks"] + `"]`},
		{"journal", `#prime-nav a[href^="` + byName["journal"] + `"]`},
		{"mail again", `#prime-nav a[href^="` + byName["mail"] + `"]`},
	}
	var out []clickMetric
	for _, s := range steps {
		out = append(out, clickMetric{s.name, b.click(t, cdp, s.selector)})
	}
	// Search: the dialog's form is a full navigation; the results page's "all"
	// link is a boosted one, so click that after loading the results.
	cdp.call(t, "Page.navigate", map[string]any{"url": b.base + a.Path("core.search", url.Values{"query": {"proposal"}})})
	ready(t, cdp, `document.readyState === "complete"`, 100)
	out = append(out, clickMetric{"search results link", b.click(t, cdp, `main a[href^="/mail/search"]`)})
	return out
}

type clickMetric struct {
	name string
	ms   float64
}

// click clicks the first element matching selector and times the htmx swap.
func (b browser) click(t *testing.T, cdp *devtools, selector string) float64 {
	q, _ := json.Marshal(selector)
	js := `new Promise(resolve => {
		const t0 = performance.now();
		document.addEventListener("htmx:afterSwap", () => resolve(performance.now() - t0), {once: true});
		document.addEventListener("htmx:noSwapError", () => resolve(-1), {once: true});
		const el = document.querySelector(` + string(q) + `);
		if (!el) { resolve(-2); return; }
		el.click();
		setTimeout(() => resolve(-3), 15000);
	})`
	v, _ := cdp.eval(t, js).(float64)
	if v < 0 {
		t.Fatalf("click on %s did not complete: %v", selector, v)
	}
	return v
}

// ready polls js until true, at most tries times of 100ms; a page that
// never becomes ready is a failed run, not a measurement of zero.
func ready(t *testing.T, cdp *devtools, js string, tries int) bool {
	for range tries {
		if ok, _ := cdp.eval(t, js).(bool); ok {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("page never became ready: %s", js)
	return false
}

// profileRun takes a CPU profile and a trace of three rounds of loads.
func (b browser) profileRun(t *testing.T, cdp *devtools, routes []struct{ name, path string }) (cpu, trace string) {
	var events []map[string]any
	cdp.call(t, "Profiler.enable", nil)
	cdp.call(t, "Profiler.start", map[string]any{"sampleInterval": 200})
	cdp.events = func(m map[string]any) {
		if m["method"] == "Tracing.dataCollected" {
			if v, ok := m["value"].([]any); ok {
				for _, e := range v {
					if em, ok := e.(map[string]any); ok {
						events = append(events, em)
					}
				}
			}
		}
	}
	cdp.call(t, "Tracing.start", map[string]any{"categories": "devtools.timeline,disabled-by-default-devtools.timeline", "transferMode": "ReportEvents"})
	// The five list pages; message and search are covered by the click run.
	for range 3 {
		for _, r := range routes[:5] {
			cdp.call(t, "Page.navigate", map[string]any{"url": b.base + r.path})
			ready(t, cdp, `document.readyState === "complete"`, 50)
		}
	}
	cdp.call(t, "Tracing.end", nil)
	for range 200 {
		if cdp.tracingDone {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var prof struct{ Profile map[string]any }
	cdp.result(t, "Profiler.stop", nil, &prof)
	if err := os.MkdirAll(*out, 0o755); err != nil {
		t.Fatal(err)
	}
	pb, _ := json.Marshal(prof.Profile)
	cpu = filepath.Join(*out, "cpu.prof.json")
	os.WriteFile(cpu, pb, 0o644)
	tb, _ := json.Marshal(events)
	trace = filepath.Join(*out, "trace.json")
	os.WriteFile(trace, tb, 0o644)
	return cpu, trace
}

// parseTiming reads a Server-Timing header into kind → milliseconds.
func parseTiming(h string) map[string]float64 {
	out := map[string]float64{}
	for _, part := range strings.Split(h, ",") {
		name, rest, _ := strings.Cut(strings.TrimSpace(part), ";")
		if _, dur, ok := strings.Cut(rest, "="); ok {
			if f, err := strconv.ParseFloat(strings.Trim(dur, `"`), 64); err == nil {
				out[name] = f
			}
		}
	}
	return out
}

// report prints the ranked ms budget.
func report(t *testing.T, routes []struct{ name, path string }, spans map[string]map[string]float64, pages []pageMetrics, htmx []clickMetric, cpu, trace string) {
	var b strings.Builder
	fmt.Fprintf(&b, "\n== per-route browser ms ==\n%-9s %8s %8s %8s %8s %8s %7s %9s\n",
		"route", "ttfb", "download", "dom", "tail", "fcp", "res", "bytes")
	var totTTFB, totDL, totDOM, totTail, totBytes int64
	var totRes int
	for _, p := range pages {
		fmt.Fprintf(&b, "%-9s %8.1f %8.1f %8.1f %8.1f %8.1f %7d %9d\n",
			p.Name, p.TTFB, p.download(), p.dom(), p.tail(), p.FCP, p.Resources, p.Encoded)
		totTTFB += int64(p.TTFB)
		totDL += int64(p.download())
		totDOM += int64(p.dom())
		totTail += int64(p.tail())
		totBytes += p.Encoded
		totRes += p.Resources
	}
	fmt.Fprintf(&b, "%-9s %8.0f %8.0f %8.0f %8.0f %29d %9d\n", "total", float64(totTTFB), float64(totDL), float64(totDOM), float64(totTail), totRes, totBytes)

	fmt.Fprintf(&b, "\n== server spans (ms, summed over %d full loads) ==\n", len(routes))
	agg := map[string]float64{}
	for _, s := range spans {
		for k, v := range s {
			agg[k] += v
		}
	}
	for _, r := range routes {
		var parts []string
		for k, v := range spans[r.name] {
			parts = append(parts, fmt.Sprintf("%s=%.1f", k, v))
		}
		sort.Strings(parts)
		fmt.Fprintf(&b, "%-9s %s\n", r.name, strings.Join(parts, " "))
	}

	fmt.Fprintf(&b, "\n== htmx clicks (ms to swap) ==\n")
	for _, c := range htmx {
		fmt.Fprintf(&b, "%-22s %8.1f\n", c.name, c.ms)
	}

	fmt.Fprintf(&b, "\n== JS engine (CDP, summed) ==\n")
	var script, layout, recalc, task float64
	for _, p := range pages {
		script += p.ScriptDur
		layout += p.LayoutDur
		recalc += p.RecalcDur
		task += p.TaskDur
	}
	fmt.Fprintf(&b, "script %.1f  layout %.1f  recalc %.1f  task %.1f\n", script, layout, recalc, task)

	type entry struct {
		label string
		ms    float64
	}
	var ranked []entry
	for k, v := range agg {
		ranked = append(ranked, entry{"server:" + k, v})
	}
	ranked = append(ranked,
		entry{"browser:ttfb", float64(totTTFB)},
		entry{"browser:download", float64(totDL)},
		entry{"browser:dom parse+exec", float64(totDOM)},
		entry{"browser:load tail", float64(totTail)},
		entry{"js:script", script},
		entry{"js:layout", layout},
		entry{"js:recalc style", recalc},
	)
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].ms > ranked[j].ms })
	fmt.Fprintf(&b, "\n== RANKED where the ms go ==\n")
	for i, e := range ranked {
		fmt.Fprintf(&b, "%2d. %-24s %8.1f ms\n", i+1, e.label, e.ms)
	}
	fmt.Fprintf(&b, "\nassets: %d requests, %d bytes encoded\n", totRes, totBytes)
	types := map[string][2]int64{}
	for _, p := range pages {
		for k, v := range p.ByType {
			e := types[k]
			e[0] += v[0]
			e[1] += v[1]
			types[k] = e
		}
	}
	for k, v := range types {
		fmt.Fprintf(&b, "  %-16s %3d req %8d bytes\n", k, v[0], v[1])
	}
	fmt.Fprintf(&b, "trace: %s\ncpu: %s\n", trace, cpu)
	t.Log("\n" + b.String())
	fmt.Print(b.String())
}

type browser struct {
	base string
	port int
}

func startChrome(t *testing.T) browser {
	bin := *chrome
	if bin == "" {
		bin = findChrome(t)
	}
	cmd := exec.Command(bin, "--headless=new", "--remote-allow-origins=*", "--hide-scrollbars", "--remote-debugging-port="+strconv.Itoa(*port), "--user-data-dir="+t.TempDir(), "about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	b := browser{port: *port}
	for range 200 {
		if resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(*port) + "/json/version"); err == nil {
			resp.Body.Close()
			return b
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("chrome did not answer on the debugging port")
	return b
}

func findChrome(t *testing.T) string {
	for _, name := range []string{"chromium", "chrome-headless-shell", "google-chrome", "chromium-browser", "chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	t.Fatal("no Chrome found; pass -chrome")
	return ""
}

type tab struct{ cdp *devtools }

func (b browser) open(t *testing.T) tab {
	req, _ := http.NewRequest(http.MethodPut, "http://127.0.0.1:"+strconv.Itoa(b.port)+"/json/new?about:blank", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var x struct{ ID, WebSocketDebuggerURL string }
	err = json.NewDecoder(resp.Body).Decode(&x)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { http.Get("http://127.0.0.1:" + strconv.Itoa(b.port) + "/json/close/" + x.ID) })
	ws, err := websocket.Dial(x.WebSocketDebuggerURL, "", "http://127.0.0.1/")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	return tab{cdp: &devtools{ws: ws}}
}

func signIn(t *testing.T, cdp *devtools, base string, cookie *http.Cookie) {
	cdp.call(t, "Network.setCookie", map[string]any{"name": cookie.Name, "value": cookie.Value, "url": base, "path": "/"})
	zone, _ := cdp.eval(t, "Intl.DateTimeFormat().resolvedOptions().timeZone").(string)
	cdp.call(t, "Network.setCookie", map[string]any{"name": "alborz_tz", "value": zone, "url": base, "path": "/"})
}

// devtools speaks the Chrome DevTools Protocol over one tab's socket.
type devtools struct {
	ws          *websocket.Conn
	id          int
	events      func(map[string]any)
	tracingDone bool
}

func (d *devtools) call(t *testing.T, method string, params any) { d.result(t, method, params, nil) }

func (d *devtools) result(t *testing.T, method string, params, into any) {
	d.id++
	if err := websocket.JSON.Send(d.ws, map[string]any{"id": d.id, "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
	for {
		var m struct {
			ID     int
			Method string
			Params json.RawMessage
			Result json.RawMessage
			Error  *struct{ Message string }
		}
		if err := websocket.JSON.Receive(d.ws, &m); err != nil {
			t.Fatal(err)
		}
		if m.ID == 0 {
			if d.events != nil {
				var ev map[string]any
				json.Unmarshal(m.Params, &ev)
				ev["method"] = m.Method
				d.events(ev)
				if m.Method == "Tracing.tracingComplete" {
					d.tracingDone = true
				}
			}
			continue
		}
		if m.ID != d.id {
			continue
		}
		if m.Error != nil {
			t.Fatal(errors.New(method + ": " + m.Error.Message))
		}
		if into != nil {
			if err := json.Unmarshal(m.Result, into); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
}

func (d *devtools) eval(t *testing.T, js string) any {
	var r struct {
		Result           struct{ Value any }
		ExceptionDetails any
	}
	d.result(t, "Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true, "awaitPromise": true}, &r)
	if r.ExceptionDetails != nil {
		t.Fatalf("js: %v", r.ExceptionDetails)
	}
	return r.Result.Value
}
