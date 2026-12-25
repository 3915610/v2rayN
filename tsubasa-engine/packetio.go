package main

import (
	"context"
	"log"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"
)

const udpQueueMaxAge = 100 * time.Millisecond

type queuedPacket struct {
	data []byte
	at   time.Time
}

type packetIO struct {
	queue     chan queuedPacket
	done      chan struct{}
	once      sync.Once
	mu        sync.Mutex
	sessions  map[uint16]*udpAssociation
	nextPort  uint32
	tunIP     netip.Addr
	upFull    atomic.Uint64
	upStale   atomic.Uint64
	downFull  atomic.Uint64
	downStale atomic.Uint64
	downWrite atomic.Uint64
}

func newPacketIO(ip netip.Addr) *packetIO {
	return &packetIO{
		queue: make(chan queuedPacket, 512), done: make(chan struct{}),
		sessions: make(map[uint16]*udpAssociation), tunIP: ip,
	}
}

func (p *packetIO) ReadPacket() ([]byte, error) {
	// ErrNoPacket 不是链路故障，而是让 relay 回到循环顶部检查进程 context。
	for {
		select {
		case <-p.done:
			time.Sleep(50 * time.Millisecond) // 避免 relay 关闭阶段热循环。
			return nil, relay.ErrNoPacket
		default:
		}
		var q queuedPacket
		select {
		case q = <-p.queue:
		default:
			timer := time.NewTimer(time.Second)
			select {
			case q = <-p.queue:
			case <-timer.C:
				return nil, relay.ErrNoPacket
			case <-p.done:
				timer.Stop()
				time.Sleep(50 * time.Millisecond)
				return nil, relay.ErrNoPacket
			}
			timer.Stop()
		}
		if time.Since(q.at) <= udpQueueMaxAge {
			return q.data, nil
		}
		p.upStale.Add(1)
	}
}

func (p *packetIO) Enqueue(pkt []byte) {
	select {
	case <-p.done:
		return
	default:
	}
	select {
	case p.queue <- queuedPacket{data: pkt, at: time.Now()}:
	default:
		// 不阻塞 SOCKS 读循环；已接收的包保持 FIFO，过期时在出队处淘汰。
		p.upFull.Add(1)
	}
}

func (p *packetIO) logDrops(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var last [5]uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			counts := [5]uint64{
				p.upFull.Load(), p.upStale.Load(),
				p.downFull.Load(), p.downStale.Load(), p.downWrite.Load(),
			}
			if counts != last {
				log.Printf("SOCKS UDP drops (total): up_full=%d up_stale=%d down_full=%d down_stale=%d down_write=%d",
					counts[0], counts[1], counts[2], counts[3], counts[4])
				last = counts
			}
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
