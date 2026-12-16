package alborz

import (
	"net/http"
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
