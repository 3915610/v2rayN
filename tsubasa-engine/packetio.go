package main

import (
	"log"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"
)

type packetIO struct {
	queue    chan []byte
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	sessions map[uint16]*udpAssociation
	nextPort uint32
	tunIP    netip.Addr
	dropped  atomic.Uint64
}

func newPacketIO(ip netip.Addr) *packetIO {
	return &packetIO{
		queue: make(chan []byte, 512), done: make(chan struct{}),
		sessions: make(map[uint16]*udpAssociation), tunIP: ip,
	}
}

func (p *packetIO) ReadPacket() ([]byte, error) {
	// ErrNoPacket 不是链路故障，而是让 relay 回到循环顶部检查进程 context。
	select {
	case pkt := <-p.queue:
		return pkt, nil
	case <-time.After(time.Second):
	case <-p.done:
		time.Sleep(50 * time.Millisecond) // 已关闭的 channel 永远可读，避免热循环。
	}
	return nil, relay.ErrNoPacket
}

func (p *packetIO) Enqueue(pkt []byte) {
	select {
	case <-p.done:
		return
	default:
	}
	select {
	case p.queue <- pkt:
	default:
		if n := p.dropped.Add(1); n%1000 == 0 {
			log.Printf("UDP queue full: dropped %d packets", n)
		}
	}
}

func (p *packetIO) WritePacket(pkt []byte) error {
	src, dst, sp, dp, payload, ok := parseIPv4UDPPacket(pkt)
	if !ok || dst != p.tunIP {
		return nil
	}
	p.mu.Lock()
	a := p.sessions[dp]
	p.mu.Unlock()
	if a != nil {
		a.deliver(src, sp, payload)
	}
	return nil
}

func (p *packetIO) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

func (p *packetIO) allocPort() (uint16, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := 0; i < 16384; i++ {
		port := uint16(49152 + (atomic.AddUint32(&p.nextPort, 1)-1)%16384)
		if _, used := p.sessions[port]; !used {
			p.sessions[port] = nil
			return port, true
		}
	}
	return 0, false
}

func (p *packetIO) register(port uint16, a *udpAssociation) {
	p.mu.Lock()
	p.sessions[port] = a
	p.mu.Unlock()
}

func (p *packetIO) releasePort(port uint16) {
	p.mu.Lock()
	delete(p.sessions, port)
	p.mu.Unlock()
}
