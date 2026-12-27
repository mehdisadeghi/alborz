package alborz

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestRefuseLocalKeepsToPublicAddresses(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:443", "10.0.0.1:443", "192.168.1.1:443",
		"172.16.0.1:443", "169.254.169.254:443", "0.0.0.0:443",
		"[::1]:443", "[fe80::1]:443", "[fd00::1]:443", "[::ffff:10.0.0.1]:443"} {
		if err := refuseLocal("tcp", addr, nil); err == nil {
			t.Errorf("%s was allowed", addr)
		}
	}
	for _, addr := range []string{"93.184.216.34:443", "[2606:2800:220:1:248:1893:25c8:1946]:443"} {
		if err := refuseLocal("tcp", addr, nil); err != nil {
			t.Errorf("%s was refused: %v", addr, err)
		}
	}
}

func TestPublicAddrTeredoChecksBothHalves(t *testing.T) {
	// Server 93.184.216.34, client 93.184.216.34 (XOR 0xffff): both public.
	if !publicAddr(netip.MustParseAddr("2001:0:5db8:d822::5db8:d822")) {
		t.Error("public Teredo address refused")
	}
	// Server 10.0.0.1, client public: must refuse on the server half.
	if publicAddr(netip.MustParseAddr("2001:0:0a00:1::5db8:d822")) {
		t.Error("Teredo with private server half allowed")
	}
	// Server public, client 10.0.0.1 (XOR 0xffff = f5ff:fffe): must refuse.
	if publicAddr(netip.MustParseAddr("2001:0:5db8:d822::f5ff:fffe")) {
		t.Error("Teredo with private client half allowed")
	}
}

func TestRemoteClientRefusesResolvedLoopbackHostname(t *testing.T) {
	_, err := NewOutgoing().Remote(time.Second).Get("https://localhost:1/")
	if err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("a hostname resolving to loopback was dialled: %v", err)
	}
}

func TestRemoteClientSpeaksOnlyHTTPS(t *testing.T) {
	c := NewOutgoing().Remote(time.Second)
	if _, err := c.Get("http://127.0.0.1:1/"); err == nil {
		t.Error("plain http was attempted")
	}
	if _, err := c.Get("https://127.0.0.1:1/"); err == nil {
		t.Error("loopback was dialled")
	}
	if c.CheckRedirect(&http.Request{}, make([]*http.Request, maxRemoteRedirects)) == nil {
		t.Error("a redirect chain past the cap was followed")
	}
}
