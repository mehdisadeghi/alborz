package filters

import "testing"

// FuzzSieveScriptReaders checks that rules and forwarding blocks written by
// users or upstream UIs are read without panicking.
func FuzzSieveScriptReaders(f *testing.F) {
	for _, seed := range []string{
		`# BEGIN ALBORZ RULES` + "\n" + `if header :contains "Subject" "spam" { fileinto "Junk"; }` + "\n" + `# END ALBORZ RULES`,
		`include :personal "alborz-rules";` + "\n" + `include :personal "custom";`,
		`redirect "user@example.org";` + "\n" + `keep;`,
		`setflag "\\Seen"; fileinto "Work";`,
		`if not header :contains ["from"] ["x"] { discard; }`,
		"\x00\xff\n\r",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, content string) {
		_, _ = readRules(content)
		_, _ = readForwarding(content)
		_ = ownScriptIn(content)
		_ = mainScriptFor(nil, content)
	})
}
