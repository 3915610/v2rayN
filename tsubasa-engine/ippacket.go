package main

import (
	"bytes"
	"encoding/binary"
	"net/netip"
)

func checksum(data []byte) uint16 {
	var sum uint32
	for len(data) >= 2 {
		sum += uint32(binary.BigEndian.Uint16(data))
		data = data[2:]
	}
	if len(data) == 1 {
		sum += uint32(data[0]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

func buildIPv4UDPPacket(srcIP, dstIP netip.Addr, srcPort, dstPort uint16, payload []byte, id uint16) []byte {
	if !srcIP.Is4() || !dstIP.Is4() || len(payload) > 65535-28 {
		return nil
	}
	p := make([]byte, 28+len(payload))
	be := binary.BigEndian
	src, dst := srcIP.As4(), dstIP.As4()
	u := p[20:]
	be.PutUint16(u, srcPort)
	be.PutUint16(u[2:], dstPort)
	be.PutUint16(u[4:], uint16(len(u)))
	copy(u[8:], payload)

	// 临时借用 IP 头末尾的 12 字节作为伪首部，避免再拷贝整个数据报。
	copy(p[8:12], src[:])
	copy(p[12:16], dst[:])
	p[17] = 17
	be.PutUint16(p[18:], uint16(len(u)))
	cs := checksum(p[8:])
	if cs == 0 {
		cs = 0xffff
	}
	be.PutUint16(u[6:], cs)

	p[0], p[8], p[9] = 0x45, 64, 17
	be.PutUint16(p[2:], uint16(len(p)))
	be.PutUint16(p[4:], id)
	p[10], p[11] = 0, 0
	copy(p[12:16], src[:])
	copy(p[16:20], dst[:])
	be.PutUint16(p[10:], checksum(p[:20]))
	return p
}

func parseIPv4UDPPacket(pkt []byte) (srcIP, dstIP netip.Addr, srcPort, dstPort uint16, payload []byte, ok bool) {
	if len(pkt) < 20 || pkt[0]>>4 != 4 || pkt[9] != 17 {
		return
	}
	be := binary.BigEndian
	ihl := int(pkt[0]&15) * 4
	total := int(be.Uint16(pkt[2:]))
	if ihl < 20 || total < ihl+8 || total > len(pkt) || be.Uint16(pkt[6:])&0x3fff != 0 {
		return
	}
	u := pkt[ihl:total]
	n := int(be.Uint16(u[4:]))
	if n < 8 || n > len(u) {
		return
	}
	return netip.AddrFrom4([4]byte(pkt[12:16])), netip.AddrFrom4([4]byte(pkt[16:20])),
		be.Uint16(u), be.Uint16(u[2:]), u[8:n], true
}

// IPv6 地址可解析，但由 association 拒绝转发。此处不支持 SOCKS 层分片。
func parseSocksUDPHeader(b []byte) (endpoint, []byte, bool) {
	if len(b) < 4 || b[2] != 0 {
		return endpoint{}, nil, false
	}
	r := bytes.NewReader(b[4:])
	e, err := readEndpoint(r, b[3])
	if err != nil {
		return endpoint{}, nil, false
	}
	return e, b[len(b)-r.Len():], true
}

func buildSocksUDPHeader(srcIP netip.Addr, srcPort uint16, payload []byte) []byte {
	b := make([]byte, 10+len(payload))
	b[3] = 1
	ip := srcIP.As4()
	copy(b[4:8], ip[:])
	binary.BigEndian.PutUint16(b[8:], srcPort)
	copy(b[10:], payload)
	return b
}
