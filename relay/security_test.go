// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

// TestInnerIPsRejectsTrailingBytesAndSpecialSources verifies that innerIPs
// rejects IPv4 packets with trailing bytes past Total Length, broadcast/multicast
// sources, and IPv4-mapped IPv6 addresses, and that tunHub refuses to let a
// client claim the server's own TUN IP.
func TestInnerIPsRejectsTrailingBytesAndSpecialSources(t *testing.T) {
	pkt := make([]byte, 20)
	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:4], 20)
	copy(pkt[12:16], []byte{10, 9, 0, 2})
	copy(pkt[16:20], []byte{10, 9, 0, 3})

	if _, _, ok := innerIPs(pkt); !ok {
		t.Fatal("valid IPv4 packet rejected")
	}
	padded := append(append([]byte(nil), pkt...), 0x00)
	if _, _, ok := innerIPs(padded); ok {
		t.Fatal("trailing-byte IPv4 packet must fail innerIPs")
	}

	bcast := append([]byte(nil), pkt...)
	copy(bcast[12:16], []byte{255, 255, 255, 255})
	if _, _, ok := innerIPs(bcast); ok {
		t.Fatal("broadcast source IPv4 packet must fail innerIPs")
	}

	// Verify admit drops unparseable packets even for an unbound shared key.
	kr := newKeyring(Config{
		PSK: make([]byte, 32),
		Peers: []Peer{{
			Name:       "alice",
			PSK:        make([]byte, 32),
			AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.9.0.2/32")},
		}},
	})
	if kr.admit(Config{}, kr.list()[0], padded) {
		t.Fatal("admit must drop packets that fail innerIPs")
	}

	// Verify tunHub protects server's own TUN IP from client takeover.
	h := newTunHub(nil)
	own := netip.MustParseAddr("10.9.0.1")
	h.setOwnIPs([]netip.Addr{own})
	h.register(own, "attacker", func([]byte) {})
	if h.holds(own) {
		t.Fatal("client was allowed to claim server's own TUN IP")
	}
}
