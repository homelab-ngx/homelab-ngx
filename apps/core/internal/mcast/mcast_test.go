package mcast

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	t.Parallel()
	f := Frame{Type: Query, Flow: 0xdeadbeef, Addr: netip.MustParseAddrPort("239.255.255.250:1900"), Payload: []byte("M-SEARCH * HTTP/1.1\r\n")}
	g, err := Parse(f.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if g.Type != f.Type || g.Flow != f.Flow || g.Addr != f.Addr || !bytes.Equal(g.Payload, f.Payload) {
		t.Errorf("got %+v, want %+v", g, f)
	}
	r, err := Parse(Frame{Type: Reply, Flow: 7}.Marshal())
	if err != nil || r.Addr != netip.MustParseAddrPort("0.0.0.0:0") || len(r.Payload) != 0 {
		t.Errorf("a reply with no address: %+v, %v", r, err)
	}
}

func TestParseRefuses(t *testing.T) {
	t.Parallel()
	ok := Frame{Type: Announce, Addr: netip.MustParseAddrPort("239.255.255.250:3702")}.Marshal()
	other := bytes.Clone(ok)
	other[0] = Version + 1
	badType := bytes.Clone(ok)
	badType[1] = 9
	big := Frame{Type: Reply, Payload: make([]byte, MaxPayload+1)}.Marshal()
	for name, b := range map[string][]byte{
		"short":         ok[:Header-1],
		"other version": other,
		"unknown type":  badType,
		"oversized":     big,
	} {
		if _, err := Parse(b); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	if _, err := Parse(Frame{Type: Reply, Payload: make([]byte, MaxPayload)}.Marshal()); err != nil {
		t.Errorf("the largest payload: %v", err)
	}
}

func TestRewrite(t *testing.T) {
	t.Parallel()
	self, lan := netip.MustParseAddr("10.99.1.2"), netip.MustParseAddr("192.168.7.5")
	for _, tc := range []struct{ in, want string }{
		{"LOCATION: http://10.99.1.2:8200/rootDesc.xml\r\n", "LOCATION: http://192.168.7.5:8200/rootDesc.xml\r\n"},
		{"<wsd:XAddrs>http://10.99.1.2:5357/abc</wsd:XAddrs>", "<wsd:XAddrs>http://192.168.7.5:5357/abc</wsd:XAddrs>"},
		{"10.99.1.2", "192.168.7.5"},
		{"a 10.99.1.2 b 10.99.1.2", "a 192.168.7.5 b 192.168.7.5"},
		// Inside longer numbers: left alone.
		{"110.99.1.2 10.99.1.25 10.99.1.2.4", "110.99.1.2 10.99.1.25 10.99.1.2.4"},
		{"110.99.1.2,10.99.1.2", "110.99.1.2,192.168.7.5"},
		{"no address here", "no address here"},
	} {
		if got := string(Rewrite([]byte(tc.in), self, lan)); got != tc.want {
			t.Errorf("Rewrite(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	in := []byte("http://10.99.1.2/")
	_ = Rewrite(in, self, lan)
	if string(in) != "http://10.99.1.2/" {
		t.Errorf("the input changed: %q", in)
	}
}

func TestAnnounces(t *testing.T) {
	t.Parallel()
	ssdp, wsd := Protocols["ssdp"], Protocols["wsd"]
	if !ssdp.Announces([]byte("NOTIFY * HTTP/1.1\r\nNTS: ssdp:alive\r\n")) || ssdp.Announces([]byte("HTTP/1.1 200 OK\r\n")) || ssdp.Announces([]byte("M-SEARCH * HTTP/1.1\r\n")) {
		t.Error("ssdp: only NOTIFY announces")
	}
	hello := `<wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/Hello</wsa:Action>`
	probe := `<wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/ProbeMatches</wsa:Action>`
	if !wsd.Announces([]byte(hello)) || !wsd.Announces([]byte(strings.Replace(hello, "Hello", "Bye", 1))) || wsd.Announces([]byte(probe)) {
		t.Error("wsd: only Hello and Bye announce")
	}
	if Protocols["gdm"].Announces != nil {
		t.Error("gdm passes announcements on")
	}
}

func TestReadConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, ConfigFile)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c, err := ReadConfig(write(`{"host":"10.99.1.1","self":"10.99.1.2","lan":"192.168.7.5","protocols":["ssdp","gdm"]}`))
	if err != nil || c.Self != netip.MustParseAddr("10.99.1.2") || len(c.Protocols) != 2 {
		t.Errorf("config %+v, %v", c, err)
	}
	if _, err := ReadConfig(write(`{"host":"10.99.1.1","self":"10.99.1.2","lan":"192.168.7.5","protocols":["mdns"]}`)); err == nil || !strings.Contains(err.Error(), "mdns") {
		t.Errorf("an unknown protocol: %v", err)
	}
	if _, err := ReadConfig(write(`{"host":"10.99.1.1","self":"10.99.1.2","protocols":[]}`)); err == nil {
		t.Error("a config with no LAN address read")
	}
}

func TestSockopt(t *testing.T) {
	t.Parallel()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	gotFD := -1
	if err := Sockopt(c, func(fd int) error {
		gotFD = fd
		return nil
	}); err != nil || gotFD < 0 {
		t.Fatalf("Sockopt(open) = fd %d, err %v", gotFD, err)
	}
	sentinel := errors.New("opt failed")
	if err := Sockopt(c, func(int) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("Sockopt(callback error) = %v, want %v", err, sentinel)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Sockopt(c, func(int) error { return nil }); err == nil {
		t.Fatal("Sockopt(closed) succeeded, want error")
	}
}
