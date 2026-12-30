// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/AFK-in-RL/tsubasa/crypto"
)

// A server that listens on one port is gone for a client whose way to that port is closed. Where
// the ports of its host that no program has lead to it too (Config.FreePorts) it has as many as
// it likes, with none to be opened, and tells each session of some, drawn for it: which they are
// says nothing to anybody else, and one that is closed is closed for few.
//
// Whether what is outside the host lets them in the host does not know: a provider's filter often
// has the one port open. A client that is told of ports which are not let in tries them in vain,
// and all of them in turn once its server has gone. So a session is told of one, until a client's
// flow has come by such a port, and then of the others.
//
// They are drawn from some of its host's that no client goes out by (SparePorts): what is sent to
// one that a client has gone out by is that client's.
type freePorts struct {
	came func(from netip.AddrPort) bool // Config.FreePorts
	draw func() uint16                  // one of them, 0 for none found (tests: another's)
	open atomic.Bool                    // a client's flow has come by one
	mu   sync.Mutex                     // held while came is asked
}

const (
	// Clear of where systems take the ports of their own flows from.
	freeFirst, freeLast = 10000, 32767
	freeUnprivFirst     = 1024
	freeTold            = 7 // how many a session is told of
	freeSpare           = 64
)

// freePortRange picks a port range clear of the host's ephemeral range [sysFirst, sysLast] when
// enough ports remain outside it, preferring [freeFirst, freeLast] and falling back to it only
// when the host range leaves fewer than freeSpare unprivileged ports.
func freePortRange(sysFirst, sysLast int) (first, last int) {
	if !(0 < sysFirst && sysFirst < sysLast && sysLast <= 65535) {
		return freeFirst, freeLast
	}
	pickOutside := func(lo, hi int) (bestLo, bestHi int) {
		bestLo, bestHi = lo, lo-1
		candidates := [][2]int{
			{lo, min(hi, sysFirst-1)},
			{max(lo, sysLast+1), hi},
		}
		for _, c := range candidates {
			if c[1]-c[0]+1 > bestHi-bestLo+1 {
				bestLo, bestHi = c[0], c[1]
			}
		}
		return bestLo, bestHi
	}
	if lo, hi := pickOutside(freeFirst, freeLast); hi-lo+1 >= freeSpare {
		return lo, hi
	}
	if lo, hi := pickOutside(freeUnprivFirst, 65535); hi-lo+1 >= freeSpare {
		return lo, hi
	}
	return freeFirst, freeLast
}

func hostFreePortRange() (first, last int) {
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return freeFirst, freeLast
	}
	var a, z int
	if n, _ := fmt.Sscan(string(b), &a, &z); n != 2 {
		return freeFirst, freeLast
	}
	return freePortRange(a, z)
}

// SparePorts draws the free ports for a run of a server (Config.Spare).
func SparePorts() (ports []uint16) {
	first, last := hostFreePortRange()
	for range freeSpare {
		if p := vacantPortIn(first, last); p != 0 && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	return ports
}

// oneOf is one of ports that no program has just now, or of all where there are none.
func oneOf(ports []uint16) uint16 {
	if len(ports) == 0 {
		return vacantPort()
	}
	for range 20 {
		if p := ports[rand.IntN(len(ports))]; vacant(int(p)) {
			return p
		}
	}
	return 0
}

func vacant(port int) bool {
	c, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
	if err == nil {
		_ = c.Close()
	}
	return err == nil
}

// vacantPort is a port that no program has just now.
func vacantPort() uint16 {
	first, last := hostFreePortRange()
	return vacantPortIn(first, last)
}

func vacantPortIn(first, last int) uint16 {
	for range 20 {
		if p := first + rand.IntN(last-first+1); vacant(p) {
			return uint16(p)
		}
	}
	return 0
}

// ports is the ports a client may make its further paths to. A server with one says so too:
// the client then knows not to look for others.
func (s *Server) ports(ss *serverSession) []uint16 {
	own := s.sayPorts
	if own == nil {
		if set, ok := s.conn.(interface{ ports() []uint16 }); ok {
			own = set.ports()
		} else if la, ok := s.conn.LocalAddr().(*net.UDPAddr); ok {
			own = []uint16{uint16(la.Port)}
		}
	}
	looks := ss.as == looking
	if s.free == nil || looks && !ss.link.PeerAnnounced(crypto.CapElsewhere) || !looks && len(s.fakes) > 0 {
		return own // a flow under TCP headers goes to the port that a client's others go to
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.free = s.free.more(ss.free)
	if looks { // a browser goes to one port of a site's: the others are for when that is cut off
		own = append(slices.Clone(own), 0)
	}
	return append(slices.Clone(own), ss.free...)
}

// more is ports with others to them, as many as a session is told of.
func (f *freePorts) more(ports []uint16) []uint16 {
	n := 1
	if f.open.Load() {
		n = freeTold
	}
	for range n - len(ports) {
		if p := f.draw(); p != 0 && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	return ports
}

// flowBegins looks where a flow that a client has begun came to, until one has come by a free
// port. The sessions that were told of one are then told of the others.
func (s *Server) flowBegins(from *net.UDPAddr) {
	f := s.free
	if f == nil || f.open.Load() || !f.mu.TryLock() {
		return
	}
	at := flowKey(from)
	go func() {
		defer f.mu.Unlock()
		if !f.came(at) {
			return
		}
		f.open.Store(true)
		s.cfg.logf("server: a client has come by a port that is not listened on: each is told of %d", freeTold)
		s.mu.Lock()
		all := slices.Collect(maps.Values(s.sessions))
		s.mu.Unlock()
		for _, ss := range all {
			ss.mu.Lock()
			told := len(ss.free) > 0
			ss.mu.Unlock()
			if told {
				ss.link.SayPorts(s.ports(ss))
			}
		}
	}()
}
