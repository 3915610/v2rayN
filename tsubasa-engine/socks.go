package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"
)

type endpoint struct {
	kind byte
	host string
	ip   netip.Addr
	port uint16
}

func readEndpoint(r io.Reader, kind byte) (endpoint, error) {
	e := endpoint{kind: kind}
	var buf [255]byte
	var n int
	switch kind {
	case 1:
		n = 4
	case 4:
		n = 16
	case 3:
		if _, err := io.ReadFull(r, buf[:1]); err != nil {
			return e, err
		}
		n = int(buf[0])
		if n == 0 {
			return e, errors.New("empty domain")
		}
	default:
		return e, errors.New("unsupported address type")
	}
	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		return e, err
	}
	if kind == 3 {
		e.host = string(buf[:n])
	} else {
		e.ip, _ = netip.AddrFromSlice(buf[:n]) // n 固定为 4 或 16。
		e.host = e.ip.String()
	}
	if _, err := io.ReadFull(r, buf[:2]); err != nil {
		return e, err
	}
	e.port = binary.BigEndian.Uint16(buf[:2])
	return e, nil
}

func readRequest(r io.Reader) (cmd byte, e endpoint, rep byte) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil || h[0] != 5 || h[2] != 0 {
		return 0, e, 1
	}
	e, err := readEndpoint(r, h[3])
	if err != nil {
		return h[1], e, 8
	}
	switch h[1] {
	case 1, 3:
		return h[1], e, 0
	default:
		return h[1], e, 7
	}
}

func writeReply(w io.Writer, rep byte, addr netip.AddrPort) error {
	b := [10]byte{5, rep, 0, 1}
	if addr.IsValid() {
		ip := addr.Addr().As4()
		copy(b[4:8], ip[:])
		binary.BigEndian.PutUint16(b[8:], addr.Port())
	}
	_, err := w.Write(b[:])
	return err
}

type dnsEntry struct {
	ip      netip.Addr
	expires time.Time
}

type server struct {
	ctx    context.Context
	client *relay.Client
	p      *packetIO
	bindIP net.IP
	safe   func(string) string
	mu     sync.Mutex
	active map[net.Conn]struct{}
	cache  map[string]dnsEntry
	wg     sync.WaitGroup
	id     atomic.Uint32
}

func newServer(ctx context.Context, client *relay.Client, p *packetIO, ln net.Listener, safe func(string) string) *server {
	ip := ln.Addr().(*net.TCPAddr).IP
	if len(ip) == 0 || ip.IsUnspecified() {
		ip = net.IPv4(127, 0, 0, 1)
	}
	return &server{
		ctx: ctx, client: client, p: p, bindIP: ip, safe: safe,
		active: make(map[net.Conn]struct{}), cache: make(map[string]dnsEntry),
	}
}

func (s *server) serve(ln net.Listener) {
	for s.ctx.Err() == nil {
		c, err := ln.Accept()
		if err != nil {
			if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			if e, ok := err.(net.Error); ok && e.Temporary() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			log.Print("SOCKS accept failed")
			return
		}
		s.mu.Lock()
		s.active[c] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				_ = c.Close()
				s.mu.Lock()
				delete(s.active, c)
				s.mu.Unlock()
			}()
			s.handle(c)
		}()
	}
}

// 只在 accept 循环返回后调用；关闭控制连接也会唤醒 association 的清理协程。
func (s *server) shutdown() {
	s.mu.Lock()
	for c := range s.active {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *server) handle(c net.Conn) {
	if err := c.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return
	}
	var h [2]byte
	if _, err := io.ReadFull(c, h[:]); err != nil || h[0] != 5 {
		return
	}
	methods := make([]byte, int(h[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if !bytes.Contains(methods, []byte{0}) {
		_, _ = c.Write([]byte{5, 255}) // 最终拒绝回复，之后无论成功与否均关闭。
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	cmd, e, rep := readRequest(c)
	if rep != 0 {
		_ = writeReply(c, rep, netip.AddrPort{})
		return
	}
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		return
	}
	if cmd == 3 {
		s.associate(c, e)
		return
	}
	if e.kind == 4 {
		_ = writeReply(c, 8, netip.AddrPort{})
		return
	}
	target := net.JoinHostPort(e.host, strconv.Itoa(int(e.port)))
	stream, err := s.client.OpenStream(target)
	if err != nil {
		if errors.Is(err, relay.ErrNoStreams) {
			log.Printf("CONNECT %q: server streams disabled", s.safe(target))
		} else {
			log.Printf("CONNECT %q: %q", s.safe(target), s.safe(err.Error()))
		}
		_ = writeReply(c, 1, netip.AddrPort{})
		return
	}
	defer stream.Close()
	if err := writeReply(c, 0, netip.AddrPort{}); err != nil {
		return
	}
	bridge(s.ctx, c, stream)
}

func bridge(ctx context.Context, a, b net.Conn) {
	const idle = 15 * time.Minute
	// 单向长流量的反向可能一直无数据，只有双向都无活动才算空闲。
	start := time.Now()
	var lastActive atomic.Int64 // 距 start 的纳秒数，初值 0 表示刚建立连接。
	expiry := func() time.Time {
		return start.Add(time.Duration(lastActive.Load()) + idle)
	}
	done := make(chan struct{}, 2)
	pump := func(dst, src net.Conn) {
		defer func() {
			// 只关闭写方向，仍允许另一端送完响应。
			if half, ok := dst.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			}
			done <- struct{}{}
		}()
		buf := make([]byte, 64*1024)
		for {
			_ = src.SetReadDeadline(expiry()) // stream 可不支持 deadline，仍阻塞读取并记录活动。
			n, err := src.Read(buf)
			if n > 0 {
				now := int64(time.Since(start))
				for prev := lastActive.Load(); prev < now && !lastActive.CompareAndSwap(prev, now); prev = lastActive.Load() {
				}
				if m, we := dst.Write(buf[:n]); we != nil || m != n {
					return
				}
			}
			if err != nil {
				var e net.Error
				if errors.As(err, &e) && e.Timeout() && time.Until(expiry()) > 0 {
					continue // 另一方向可能在本次 Read 阻塞期间延长了截止时间。
				}
				return
			}
		}
	}
	go pump(a, b)
	go pump(b, a)
	left := 2
	select {
	case <-ctx.Done():
	case <-done:
		left--
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-done:
			left--
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	_ = a.Close()
	_ = b.Close()
	for ; left > 0; left-- {
		<-done
	}
}

func (s *server) resolve(ctx context.Context, host string) (netip.Addr, bool) {
	s.mu.Lock()
	entry, ok := s.cache[host]
	s.mu.Unlock()
	if ok && time.Now().Before(entry.expires) {
		return entry.ip, true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return netip.Addr{}, false
	}
	ip, ok := netip.AddrFromSlice(ips[0].To4())
	if !ok {
		return netip.Addr{}, false
	}
	s.mu.Lock()
	if len(s.cache) >= 4096 {
		clear(s.cache)
	}
	s.cache[host] = dnsEntry{ip, time.Now().Add(time.Minute)}
	s.mu.Unlock()
	return ip, true
}

type udpAssociation struct {
	sock       *net.UDPConn
	mu         sync.Mutex
	peer       netip.AddrPort
	lastActive atomic.Int64
	p          *packetIO
	out        chan socksDatagram
	closed     bool // 与 out 的发送及关闭共用 mu。
}

type socksDatagram struct {
	peer netip.AddrPort
	wire []byte
	buf  *[2048]byte
	at   time.Time
}

var socksDatagramPool = sync.Pool{New: func() any { return new([2048]byte) }}

func (a *udpAssociation) touch() { a.lastActive.Store(time.Now().UnixNano()) }

func (a *udpAssociation) acceptPeer(from netip.AddrPort, filter endpoint) bool {
	if filter.kind == 1 && !filter.ip.IsUnspecified() {
		if filter.ip != from.Addr() || (filter.port != 0 && filter.port != from.Port()) {
			return false
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// 锁定完整源端点，防止另一个发送者接管此 association 的回包。
	if !a.peer.IsValid() {
		a.peer = from
	}
	return a.peer == from
}

func (a *udpAssociation) deliver(ip netip.Addr, port uint16, payload []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || !a.peer.IsValid() {
		return
	}
	if len(a.out) == cap(a.out) { // 发送方由 mu 串行，接收方只会腾出槽位。
		a.p.downFull.Add(1)
		return
	}
	d := socksDatagram{peer: a.peer, at: time.Now()}
	if len(payload) <= 2048-10 {
		d.buf = socksDatagramPool.Get().(*[2048]byte)
		d.wire = d.buf[:10+len(payload)]
		copy(d.wire[:4], "\x00\x00\x00\x01") // RSV, FRAG=0, ATYP=IPv4。
		ip4 := ip.As4()
		copy(d.wire[4:8], ip4[:])
		binary.BigEndian.PutUint16(d.wire[8:10], port)
		copy(d.wire[10:], payload) // relay 可在 WritePacket 返回后复用输入。
	} else {
		d.wire = buildSocksUDPHeader(ip, port, payload)
	}
	a.out <- d
}

func (a *udpAssociation) sendDownlink() {
	for d := range a.out {
		switch {
		case time.Since(d.at) > udpQueueMaxAge:
			a.p.downStale.Add(1)
		default:
			err := a.sock.SetWriteDeadline(time.Now().Add(10 * time.Millisecond))
			if err == nil {
				_, err = a.sock.WriteToUDPAddrPort(d.wire, d.peer)
			}
			if err == nil {
				a.touch()
			} else if !errors.Is(err, net.ErrClosed) {
				a.p.downWrite.Add(1)
			}
		}
		if d.buf != nil {
			socksDatagramPool.Put(d.buf)
		}
	}
}

func (s *server) associate(c net.Conn, filter endpoint) {
	// BND 回复固定 IPv4，不能把具体 IPv6 监听伪装成 IPv4 地址。
	if s.bindIP.To4() == nil {
		_ = writeReply(c, 1, netip.AddrPort{})
		return
	}
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: s.bindIP})
	if err != nil {
		_ = writeReply(c, 1, netip.AddrPort{})
		return
	}
	defer sock.Close()
	if err := sock.SetReadBuffer(1024 * 1024); err != nil {
		log.Print("SOCKS UDP: could not set receive buffer")
	}
	if err := sock.SetWriteBuffer(512 * 1024); err != nil {
		log.Print("SOCKS UDP: could not set send buffer")
	}
	port, ok := s.p.allocPort()
	if !ok {
		_ = writeReply(c, 1, netip.AddrPort{})
		return
	}
	a := &udpAssociation{sock: sock, p: s.p, out: make(chan socksDatagram, 8192)}
	a.touch()
	s.p.register(port, a)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		a.sendDownlink()
	}()
	defer func() {
		s.p.releasePort(port)
		_ = sock.Close()
		a.mu.Lock()
		a.closed = true
		close(a.out)
		a.mu.Unlock()
		<-writerDone
	}()
	bound := sock.LocalAddr().(*net.UDPAddr).AddrPort()
	if err := writeReply(c, 0, netip.AddrPortFrom(bound.Addr().Unmap(), bound.Port())); err != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	controlDone := make(chan struct{})
	go func() {
		defer close(controlDone)
		_, _ = io.Copy(io.Discard, c) // 只关心控制连接是否结束。
		cancel()
		_ = sock.Close()
	}()
	defer func() {
		cancel()
		_ = c.Close()
		<-controlDone
	}()
	buf := make([]byte, 65535)
	for ctx.Err() == nil {
		expiry := time.Unix(0, a.lastActive.Load()).Add(5 * time.Minute)
		if !time.Now().Before(expiry) {
			return
		}
		if err := sock.SetReadDeadline(expiry); err != nil {
			return
		}
		n, from, err := sock.ReadFromUDPAddrPort(buf)
		if err != nil {
			if e, ok := err.(net.Error); ok && e.Timeout() {
				continue // 回包可能延长了活动窗口，重新读取时间戳。
			}
			return
		}
		target, payload, ok := parseSocksUDPHeader(buf[:n])
		if !ok || target.kind == 4 || len(payload) > 65535-28 {
			continue
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		if !a.acceptPeer(from, filter) {
			continue
		}
		a.touch()
		ip := target.ip
		if target.kind == 3 {
			ip, ok = s.resolve(ctx, target.host)
			if !ok {
				continue
			}
		}
		s.p.Enqueue(buildIPv4UDPPacket(s.p.tunIP, ip, port, target.port, payload, uint16(s.id.Add(1))))
	}
}
