// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux || windows || (darwin && !ios)

package faketcp

import (
	"bytes"
	"net/netip"
	"testing"
)

func TestReadStreamOffsets(t *testing.T) {
	server := netip.MustParseAddrPort("127.0.0.1:15300")
	for _, first := range []uint32{100, 0xfffffff0} {
		ep := NewEndpoint(server.Addr(), 40000, server.Addr(), server.Port(), 1)
		ep.st, ep.rcvSeq = stateEstab, first
		c := &Conn{server: server, first: first, ep: ep}
		for _, offset := range []int{0, 1260, 0, 500, -10} {
			// Two application-data records coalesced in one TCP segment.
			one := []byte{0x17, 3, 3, 0, 1, 42}
			c.more = c.take(segment{srcIP: server.Addr(), srcPort: server.Port(), seq: first + uint32(offset), flags: flagACK, payload: bytes.Repeat(one, 2)})
			for i := range 2 {
				var b [64]byte
				n, err := c.Read(b[:])
				if err != nil || !bytes.Equal(b[:n], one) || c.At() != offset+i*len(one) {
					t.Fatalf("first=%d, offset=%d, record=%d: at=%d, data=%x, err=%v", first, offset, i, c.At(), b[:n], err)
				}
			}
		}
	}
}
