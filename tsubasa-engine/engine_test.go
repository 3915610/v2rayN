package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"
)

func TestReadRequest(t *testing.T) {
	tests := []struct {
		cmd, kind, rep byte
		addr           []byte
		host           string
	}{
		{1, 3, 0, []byte("\x04test"), "test"},
		{1, 1, 0, []byte{192, 0, 2, 1}, "192.0.2.1"},
		{1, 4, 0, make([]byte, 16), "::"},
		{3, 1, 0, make([]byte, 4), "0.0.0.0"},
		{99, 1, 7, make([]byte, 4), ""},
		{2, 1, 7, make([]byte, 4), ""},
		{1, 2, 8, nil, ""},
		{1, 3, 8, []byte{0}, ""},
	}
	for _, tc := range tests {
		b := append([]byte{5, tc.cmd, 0, tc.kind}, tc.addr...)
		cmd, e, rep := readRequest(bytes.NewReader(append(b, 1, 187)))
		if rep != tc.rep || cmd != tc.cmd || (rep == 0 && (e.host != tc.host || e.kind != tc.kind || e.port != 443)) {
			t.Errorf("cmd=%d atyp=%d: got %d %+v rep=%d", tc.cmd, tc.kind, cmd, e, rep)
		}
	}
}

func TestIPRoundTrip(t *testing.T) {
	src := netip.MustParseAddr("10.9.0.2")
	dst := netip.MustParseAddr("192.0.2.7")
	for _, data := range [][]byte{nil, []byte("even"), []byte("odd")} {
		p := buildIPv4UDPPacket(src, dst, 49152, 53, data, 42)
		a, b, sp, dp, body, ok := parseIPv4UDPPacket(p)
		if !ok || a != src || b != dst || sp != 49152 || dp != 53 || !bytes.Equal(body, data) {
			t.Fatalf("round trip failed: %x", p)
		}
		if checksum(p[:20]) != 0 || binary.BigEndian.Uint16(p[4:6]) != 42 {
			t.Fatal("bad IP header")
		}
		pseudo := make([]byte, 12)
		copy(pseudo, p[12:20])
		pseudo[9] = 17
		binary.BigEndian.PutUint16(pseudo[10:], uint16(len(p)-20))
		if checksum(append(pseudo, p[20:]...)) != 0 || binary.BigEndian.Uint16(p[26:]) == 0 {
			t.Fatal("bad UDP checksum")
		}
	}
}

func TestPacketBounds(t *testing.T) {
	ip := netip.MustParseAddr("10.9.0.2")
	for _, mutate := range []func([]byte){
		func(b []byte) { b[0] = 0x44 },
		func(b []byte) { b[0] = 0x4f },
		func(b []byte) { b[3]-- },
		func(b []byte) { b[3]++ },
		func(b []byte) { b[6] = 0x20 },
		func(b []byte) { b[7] = 1 },
		func(b []byte) { b[25] = 7 },
		func(b []byte) { b[25] = 9 },
	} {
		b := buildIPv4UDPPacket(ip, ip, 1, 2, nil, 0)
		mutate(b)
		if _, _, _, _, _, ok := parseIPv4UDPPacket(b); ok {
			t.Fatalf("accepted malformed packet: %x", b)
		}
	}
}

func TestSocksUDP(t *testing.T) {
	ip := netip.MustParseAddr("198.51.100.1")
	b := buildSocksUDPHeader(ip, 1234, []byte("hello"))
	e, payload, ok := parseSocksUDPHeader(b)
	if !ok || e.ip != ip || e.port != 1234 || string(payload) != "hello" {
		t.Fatal("IPv4 UDP header")
	}
	b[2] = 1
	if _, _, ok := parseSocksUDPHeader(b); ok {
		t.Fatal("accepted FRAG")
	}
	e, payload, ok = parseSocksUDPHeader([]byte("\x00\x00\x00\x03\x04test\x00\x35payload"))
	if !ok || e.kind != 3 || e.host != "test" || e.port != 53 || string(payload) != "payload" {
		t.Fatal("domain UDP header")
	}
}

func TestNormalize(t *testing.T) {
	c := config{Password: "x", Servers: []string{"192.0.2.1:123"}, Paths: 17}
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.Paths != 1 || c.TunAddr != "10.9.0.2/24" || c.tunIP.String() != "10.9.0.2" || c.SocksListen != "127.0.0.1:0" {
		t.Fatal("incorrect defaults")
	}
	for _, change := range []func(*config){
		func(c *config) { c.PortHopSeconds = 3 },
		func(c *config) { c.PortRange = "99-99" },
		func(c *config) { c.Password = "" },
		func(c *config) { c.Servers = nil },
		func(c *config) { c.TunAddr = "::1/128" },
	} {
		bad := c
		change(&bad)
		if bad.normalize() == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}

func TestPacketIO(t *testing.T) {
	ip := netip.MustParseAddr("10.9.0.2")
	p := newPacketIO(ip)
	defer p.Close()
	p.Enqueue([]byte{42})
	if b, err := p.ReadPacket(); err != nil || !bytes.Equal(b, []byte{42}) {
		t.Fatalf("queue read: %v %v", b, err)
	}
	start := time.Now()
	ch := make(chan error, 1)
	go func() {
		_, err := p.ReadPacket()
		ch <- err
	}()
	select {
	case err := <-ch:
		if !errors.Is(err, relay.ErrNoPacket) || time.Since(start) < 900*time.Millisecond {
			t.Fatalf("unexpected idle return: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("blocked idle read")
	}
	b := buildIPv4UDPPacket(ip, ip, 1, 2, nil, 0)
	if err := p.WritePacket(b); err != nil {
		t.Fatal(err)
	}
	b[9] = 6
	if err := p.WritePacket(b); err != nil {
		t.Fatal(err)
	}
}

func TestPortReservations(t *testing.T) {
	p := newPacketIO(netip.MustParseAddr("10.9.0.2"))
	defer p.Close()
	for i := 49152; i <= 65535; i++ {
		if port, ok := p.allocPort(); !ok || int(port) != i {
			t.Fatalf("reservation %d: %d, %v", i, port, ok)
		}
	}
	if _, ok := p.allocPort(); ok {
		t.Fatal("allocated duplicate port")
	}
	p.releasePort(50000)
	if port, ok := p.allocPort(); !ok || port != 50000 {
		t.Fatal("failed to recycle port")
	}
}
