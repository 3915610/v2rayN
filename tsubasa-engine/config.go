package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
)

type config struct {
	Name           string   `json:"name"`
	Servers        []string `json:"servers"`
	Password       string   `json:"password"`
	FEC            bool     `json:"fec"`
	Obfs           bool     `json:"obfs"`
	Paths          int      `json:"paths"`
	PortRange      string   `json:"portRange"`
	PortHopSeconds int      `json:"portHopSeconds"`
	SocksListen    string   `json:"socksListen"`
	TunAddr        string   `json:"tunAddr"`
	tunIP          netip.Addr
}

func (c *config) safe(s string) string {
	if c.Password == "" { // 空串 ReplaceAll 会在每个字符间插入替换文本
		return s
	}
	return strings.ReplaceAll(s, c.Password, "[redacted]")
}

func (c *config) normalize() error {
	if strings.TrimSpace(c.Password) == "" {
		return errors.New("password required")
	}
	if len(c.Servers) == 0 {
		return errors.New("servers required")
	}
	if c.Paths < 1 || c.Paths > crypto.MaxPaths {
		c.Paths = 1
	}
	n := c.PortHopSeconds
	if n < 0 || (n > 0 && n < 5) || int64(n) > math.MaxInt64/int64(time.Second) {
		return errors.New("portHopSeconds must fit a duration and be 0 or at least 5")
	}
	if c.PortRange != "" {
		a, b, ok := strings.Cut(c.PortRange, "-")
		lo, e1 := strconv.ParseUint(a, 10, 16)
		hi, e2 := strconv.ParseUint(b, 10, 16)
		if !ok || e1 != nil || e2 != nil || lo == 0 || hi <= lo {
			return errors.New("portRange must be first-last, 1 <= first < last <= 65535")
		}
	}
	if c.SocksListen == "" {
		c.SocksListen = "127.0.0.1:0"
	}
	if c.TunAddr == "" {
		c.TunAddr = "10.9.0.2/24"
	}
	p, err := netip.ParsePrefix(strings.TrimSpace(c.TunAddr))
	if err != nil || !p.Addr().Is4() {
		return errors.New("tunAddr must be an IPv4 prefix")
	}
	c.tunIP = p.Addr()
	return nil
}

func parseServers(ctx context.Context, values []string) ([]*net.UDPAddr, error) {
	out := make([]*net.UDPAddr, 0, len(values))
	for i, raw := range values {
		host, port, err := net.SplitHostPort(strings.TrimSpace(raw))
		if err != nil || host == "" {
			return nil, fmt.Errorf("servers[%d]: expected host:port", i)
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("servers[%d]: invalid port", i)
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("servers[%d]: resolution failed", i)
			}
			best := ips[0]
			for _, ip := range ips {
				if v4 := ip.To4(); v4 != nil {
					best = v4
					break
				}
			}
			var ok bool
			addr, ok = netip.AddrFromSlice(best)
			if !ok {
				return nil, fmt.Errorf("servers[%d]: invalid DNS result", i)
			}
		}
		out = append(out, net.UDPAddrFromAddrPort(netip.AddrPortFrom(addr.Unmap(), uint16(n))))
	}
	return out, nil
}
