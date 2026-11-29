package mail

import (
	"html/template"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/textproto"
	"golang.org/x/net/publicsuffix"

	"git.mehdix.org/alborz"
)

// Indicators state facts, never a verdict; only what needs no argument earns a colour.

// Grade is how an indicator is shown.
type Grade int

const (
	Fact Grade = iota
	Caution
	Alarm
)

type Indicator struct {
	Key   string // locale key under indicator.
	Args  []any
	Grade Grade
}

// Score is a spam score and its junk threshold, zero when unnamed.
type Score struct {
	Value, Limit float64
	Text         string
}

// LTR is an argument that reads left to right whatever the page does: a domain, a name in Latin.
type LTR string

// Text is the indicator in the page's words.
func (t Indicator) Text(words interface{ Tf(string, ...any) string }) template.HTML {
	args := make([]any, len(t.Args))
	for i, arg := range t.Args {
		switch v := arg.(type) {
		case LTR:
			args[i] = `<bdi class="ltr">` + template.HTMLEscapeString(string(v)) + `</bdi>`
		case string:
			args[i] = template.HTMLEscapeString(v)
		default:
			args[i] = arg
		}
	}
	return template.HTML(words.Tf(t.Key, args...))
}

// Evidence is what the checks read.
type Evidence struct {
	Header  textproto.Header
	Trusted string
	Auth    *AuthResults
	Subject string
	// Name and From are the author's display name and address.
	Name string
	From string
	// Known reports whether an address is in the reader's address books; nil where none are read.
	Known func(addr string) bool
	// Named is set when the author's name borrows a known domain.
	Named *NamedDomain
	// MoneyWords are the locale's words for money and access.
	MoneyWords []string
	// Anchors are the links of the HTML part, read when the message opens.
	Anchors []AnchorClaim
}

// NamedDomain is a name borrowed from a domain in the reader's inbox.
type NamedDomain struct {
	Word, Known, Sender string
}

// A link whose click lands in a bucket opens a file anyone may have put
// there, not a page of the sender's site; a wallet never asks to be
// approved through one. Of itself a caution; a money subject earns the
// alarm.
func bucketLinks(e *Evidence) []Indicator {
	for _, a := range e.Anchors {
		gone := linkHost(a.Href)
		if gone == "" || !inBucket(gone) {
			continue
		}
		grade := Caution
		if e.MoneySubject() {
			grade = Alarm
		}
		return []Indicator{{Key: "indicator.bucketlink", Grade: grade, Args: []any{LTR(gone)}}}
	}
	return nil
}

// objectHosts are the hosts of files put in buckets and of apps thrown up
// on borrowed ground, where pages of a sender's site are never found.
var objectHosts = []string{
	"s3.amazonaws.com", "blob.core.windows.net", "storage.googleapis.com",
	"digitaloceanspaces.com", "r2.dev", "storage.oraclecloud.com",
	"herokuapp.com", "netlify.app", "vercel.app", "pages.dev",
	"workers.dev", "glitch.me", "repl.co", "web.app", "firebaseapp.com",
	"github.io", "azurewebsites.net", "cloudfunctions.net", "run.app",
}

func inBucket(host string) bool {
	// A bucket of a region is named s3.<region>.amazonaws.com, whatever
	// label carries the bucket's name before it; the path form speaks
	// through s3.amazonaws.com and the legacy s3-<region> hosts.
	if strings.HasSuffix(host, "amazonaws.com") {
		label := strings.TrimSuffix(host, ".amazonaws.com")
		if label == "s3" || strings.HasPrefix(label, "s3-") || strings.HasPrefix(label, "s3.") || strings.Contains(host, ".s3.") {
			return true
		}
	}
	for _, o := range objectHosts {
		if host == o || strings.HasSuffix(host, "."+o) {
			return true
		}
	}
	return false
}

// Where the big senders stand between a link's words and its click, a
// mismatch is how they work, not how they cheat. Only domains a sender
// owns are here: a public shortener is skipped by no one, for anyone may
// wrap a lie in it. A tracker missing from the list earns a caution,
// never a judgment.
var sendersOfClicks = map[string]bool{
	"sendgrid.net": true, "list-manage.com": true,
}

// A name for a file is not a host, whatever its ending says.
var fileExtensions = map[string]bool{
	"pdf": true, "doc": true, "docx": true, "xls": true, "xlsx": true,
	"ppt": true, "pptx": true, "zip": true, "rar": true, "7z": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true,
	"md": true, "txt": true, "csv": true, "ics": true,
}

type check func(e *Evidence) []Indicator

// AnchorClaim pairs a link's words with the address a click leaves for.
type AnchorClaim struct{ Text, Href string }

var checks = []check{scannerScore, twoScanners, failedAuthentication, weakAuthentication, namedElsewhere, moneySubject, lyingLinks, bucketLinks}

// added are the checks build options bring.
var added []check

// AddCheck adds a check from an init, the seam of an add-on (ADR 82).
func AddCheck(c func(e *Evidence) []Indicator) { added = append(added, c) }

// Indicators runs every check over the evidence, alarms first.
func Indicators(e *Evidence) []Indicator {
	var out, more []Indicator
	for _, s := range checks {
		out = append(out, s(e)...)
	}
	for _, s := range added {
		more = append(more, s(e)...)
	}
	out = append(out, more...)
	if unvouchedRequest(e, more) {
		for i := range out {
			switch out[i].Key {
			case "indicator.spfonly", "indicator.namedelsewhere", "indicator.moneysubject":
				out[i].Grade = Caution
			}
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Grade > out[j-1].Grade; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Mark is the colour a message earns from its indicators.
func Mark(indicators []Indicator, notJunk bool) Grade {
	if notJunk {
		return Fact
	}
	grade := Fact
	for _, t := range indicators {
		if t.Grade > grade {
			grade = t.Grade
		}
	}
	return grade
}

// Warnings are the indicators that earned a colour.
func Warnings(indicators []Indicator) []Indicator {
	var out []Indicator
	for _, t := range indicators {
		if t.Grade > Fact {
			out = append(out, t)
		}
	}
	return out
}

var notJunkKeywords = []imap.Flag{"$NotJunk", "NotJunk"}

func (msg *IMAPMessage) NotJunk() bool {
	return slices.ContainsFunc(notJunkKeywords, msg.HasFlag)
}

// Where a verdict sits does not say who wrote it; two families at once do.
var (
	rspamdHeaders       = []string{"X-Spamd-Result", "X-Migadu-Spam-Score", "X-Rspamd-Score", "X-Spamd-Bar"}
	spamAssassinHeaders = []string{"X-Spam-Status", "X-Spam-Checker-Version", "X-Spam-Report", "X-Spam-Level"}
)

func hasAny(h textproto.Header, keys []string) bool {
	return slices.ContainsFunc(keys, h.Has)
}

func twoScanners(e *Evidence) []Indicator {
	if !hasAny(e.Header, rspamdHeaders) || !hasAny(e.Header, spamAssassinHeaders) {
		return nil
	}
	return []Indicator{{Key: "indicator.twoscanners"}}
}

var spamdResult = regexp.MustCompile(`\[\s*(-?[0-9.]+)\s*/\s*([0-9.]+)\s*\]`)

func scannerScore(e *Evidence) []Indicator {
	s, ok := readScore(e.Header)
	if !ok {
		return nil
	}
	grade := Fact
	if s.Limit > 0 && s.Value >= s.Limit {
		grade = Caution
	}
	if s.Limit > 0 {
		return []Indicator{{Key: "indicator.scorelimit", Args: []any{s.Text, strconv.FormatFloat(s.Limit, 'f', -1, 64)}, Grade: grade}}
	}
	return []Indicator{{Key: "indicator.score", Args: []any{s.Text}, Grade: grade}}
}

// Of disagreeing values, which is the server's cannot be known.
func single(h textproto.Header, key string) string {
	var value string
	fields := h.FieldsByKey(key)
	for fields.Next() {
		v := strings.TrimSpace(fields.Value())
		if value != "" && v != value {
			return ""
		}
		value = v
	}
	return value
}

func readScore(h textproto.Header) (Score, bool) {
	if line := single(h, "X-Spamd-Result"); line != "" {
		if m := spamdResult.FindStringSubmatch(line); m != nil {
			value, _ := strconv.ParseFloat(m[1], 64)
			limit, _ := strconv.ParseFloat(m[2], 64)
			return Score{Value: value, Limit: limit, Text: m[1]}, true
		}
	}
	for _, key := range []string{"X-Migadu-Spam-Score", "X-Spam-Score", "X-Rspamd-Score"} {
		if v := single(h, key); v != "" {
			if value, err := strconv.ParseFloat(v, 64); err == nil {
				return Score{Value: value, Text: v}, true
			}
		}
	}
	return Score{}, false
}

func failedAuthentication(e *Evidence) []Indicator {
	r := e.Auth
	if r == nil || !r.Failed() {
		return nil
	}
	return []Indicator{{Key: "indicator.authfailed", Grade: Caution,
		Args: []any{or(r.SPF, "none"), or(r.DKIM, "none"), or(r.DMARC, "none")}}}
}

func or(value, empty string) string {
	if value == "" {
		return empty
	}
	return value
}

// SPF alone speaks for the envelope domain, which the sender chose.
func weakAuthentication(e *Evidence) []Indicator {
	r := e.Auth
	if r == nil {
		return nil
	}
	dkim, dmarc := strings.ToLower(r.DKIM), strings.ToLower(r.DMARC)
	if dkim == "pass" || dmarc == "pass" || r.Failed() {
		// A refusal is said once, by failedAuthentication.
		return nil
	}
	return []Indicator{{Key: "indicator.spfonly", Args: []any{r.SPF, r.DKIM, r.DMARC}}}
}

// Authentication vouches for a domain, not for the name in front of it.
func unvouchedRequest(e *Evidence, more []Indicator) bool {
	return e.MoneySubject() && (len(weakAuthentication(e)) > 0 || len(failedAuthentication(e)) > 0 ||
		len(namedElsewhere(e)) > 0 || len(Warnings(more)) > 0)
}

func namedElsewhere(e *Evidence) []Indicator {
	if e.Named == nil {
		return nil
	}
	return []Indicator{{Key: "indicator.namedelsewhere", Args: []any{e.Named.Word, LTR(e.Named.Known), LTR(e.Named.Sender)}}}
}

func moneySubject(e *Evidence) []Indicator {
	if !e.MoneySubject() {
		return nil
	}
	return []Indicator{{Key: "indicator.moneysubject"}}
}

// MoneySubject reports whether the subject holds a word for money or access.
func (e *Evidence) MoneySubject() bool {
	subject := strings.ToLower(e.Subject)
	for _, word := range e.MoneyWords {
		if word = strings.ToLower(strings.TrimSpace(word)); word != "" && strings.Contains(subject, word) {
			return true
		}
	}
	return false
}

// A link's words name a host the click never reaches. Of itself a warning
// sits at caution: newsletters send their readers through trackers whose
// host matches nothing written. A money subject beside the lie earns the
// alarm.
func lyingLinks(e *Evidence) []Indicator {
	for _, a := range e.Anchors {
		gone := linkHost(a.Href)
		if gone == "" || sendersOfClicks[gone] {
			continue
		}
		shown := textHost(a.Text)
		if shown == "" || sameSite(shown, gone) {
			continue
		}
		// A regional site of the same name (amazon.com, amazon.de) is not a lie.
		if _, shownLabel := registrable(shown); shownLabel != "" {
			if _, goneLabel := registrable(gone); goneLabel == shownLabel {
				continue
			}
		}
		grade := Caution
		if e.MoneySubject() {
			grade = Alarm
		}
		return []Indicator{{Key: "indicator.lyinglink", Grade: grade, Args: []any{LTR(shown), LTR(gone)}}}
	}
	return nil
}

// textHost reads the host a link's words spell out, with or without a scheme.
func textHost(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.IndexAny(text, " \t\r\n"); i > 0 {
		text = text[:i]
	}
	if text == "" || strings.Contains(text, "@") || !strings.Contains(text, ".") {
		return ""
	}
	if fileExtensions[strings.ToLower(text[strings.LastIndexByte(text, '.')+1:])] {
		return ""
	}
	if !strings.Contains(text, "://") {
		text = "http://" + text
	}
	host, err := url.Parse(text)
	if err != nil || host == nil || host.Hostname() == "" {
		return ""
	}
	domain, _ := registrable(host.Hostname())
	return domain
}

// linkHost reads the host a click is sent to; only web links are judged.
// A raw IP belongs to no domain, so it stands as itself: a link whose
// words name a site and whose click goes to an address is a lie already.
func linkHost(href string) string {
	u, err := url.Parse(href)
	if err != nil || u == nil {
		return ""
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if net.ParseIP(host) != nil {
		return host
	}
	domain, _ := registrable(host)
	if domain == "" {
		// A bucket host (s3.amazonaws.com) is a public suffix of its own;
		// it stands as itself, as an address does.
		return host
	}
	return domain
}

// Of one site, a host and the site it belongs to are the same.
func sameSite(a, b string) bool {
	return a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

type senderBook struct {
	// Keyed by first label, so names are checked against the reader's own mail, not a brand list.
	received map[string]string
}

// Shorter words like "de" or "the" are parts of too many names and domains.
const nameWordMin = 4

const (
	senderBookTTL  = time.Hour
	senderBookSpan = 2000
)

func (p *Mailboxes) senderBookFor(s *alborz.Login) *senderBook {
	return p.senderBooks.Warm(s.Username(), func() (*senderBook, error) {
		book := &senderBook{}
		err := s.DoIMAPBackground(func(c *imapclient.Client) error {
			authors, _, err := addressesIn(c, "inbox", func(env *imap.Envelope) []imap.Address { return env.From })
			book.received = map[string]string{}
			for addr := range authors {
				domain, label := registrable(addr)
				// Two domains can share a label; map order is random, so pick stably.
				if held, ok := book.received[label]; len(label) >= nameWordMin && (!ok || domain < held) {
					book.received[label] = domain
				}
			}
			return err
		})
		return book, err
	})
}

func addressesIn(c *imapclient.Client, role string, pick func(*imap.Envelope) []imap.Address) (map[string]int, string, error) {
	out := map[string]int{}
	mbox, err := getMailboxByRole(c, role)
	if err != nil || mbox == nil {
		return out, "", err
	}
	// Read-write: after EXAMINE the next STORE on this connection fails.
	sel, err := c.Select(mbox.Name(), nil).Wait()
	if err != nil || sel.NumMessages == 0 {
		return out, mbox.Name(), err
	}
	from := uint32(1)
	if sel.NumMessages > senderBookSpan {
		from = sel.NumMessages - senderBookSpan + 1
	}
	var set imap.SeqSet
	set.AddRange(from, sel.NumMessages)
	msgs, err := c.Fetch(set, &imap.FetchOptions{Envelope: true}).Collect()
	if err != nil {
		return out, mbox.Name(), err
	}
	for _, m := range msgs {
		if m.Envelope == nil {
			continue
		}
		for _, a := range pick(m.Envelope) {
			if addr := strings.ToLower(a.Addr()); addr != "" {
				out[addr]++
			}
		}
	}
	return out, mbox.Name(), nil
}

func registrable(addr string) (domain, label string) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	domain, err := publicsuffix.EffectiveTLDPlusOne(addr[strings.LastIndex(addr, "@")+1:])
	if err != nil {
		return "", ""
	}
	label, _, _ = strings.Cut(domain, ".")
	return domain, label
}

// A host carrying the word anywhere is not borrowing it: a wrong warning is worse than none.
func (b senderBook) named(name, addr string) *NamedDomain {
	sender, _ := registrable(addr)
	if sender == "" {
		return nil
	}
	host := strings.ToLower(addr[strings.LastIndex(addr, "@")+1:])
	words := strings.FieldsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, word := range words {
		label := strings.ToLower(word)
		known, ok := b.received[label]
		if !ok || strings.Contains(host, label) || known == sender {
			continue
		}
		return &NamedDomain{Word: word, Known: known, Sender: sender}
	}
	return nil
}
