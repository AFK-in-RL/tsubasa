// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/mesh"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func udpListen(t testing.TB) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	setUDPBuffers(c) // as ListenUDP gives the commands' wire sockets
	return c
}

// startEcho launches a UDP echo server that mirrors every datagram back to its
// sender until ctx is cancelled.
func startEcho(ctx context.Context, t testing.TB) *net.UDPAddr {
	t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer c.Close()
		b := make([]byte, maxDatagram)
		for {
			if ctx.Err() != nil {
				return
			}
			_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, a, err := c.ReadFromUDP(b)
			if err != nil {
				continue
			}
			_, _ = c.WriteToUDP(b[:n], a)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr)
}

func TestRelayEchoEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := Config{
		PSK:     crypto.DerivePSK("integration test pre-shared key, long"),
		Win:     sizing.Window{Lo: 312, Hi: 532},
		MaxWire: 1452,
		Policy:  sizing.Auto,
		Idle:    30 * time.Second,
	}

	upstream := startEcho(ctx, t)

	srvConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer srvConn.Close()
	go NewServer(srvConn, upstream, cfg).Run(ctx)

	localConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer localConn.Close()
	cli := NewClient(localConn, srvConn.LocalAddr().(*net.UDPAddr), cfg, 0)
	if err := cli.Start(ctx); err != nil {
		t.Fatalf("client start: %v", err)
	}

	app, err := net.DialUDP("udp", nil, localConn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	// 500 B lands inside [312,532] -> must be padded; 8000 B -> must be split.
	for _, n := range []int{500, 1, 50, 200, 533, 1500, 8000} {
		msg := make([]byte, n)
		for i := range msg {
			msg[i] = byte(i*7 + n)
		}
		if _, err := app.Write(msg); err != nil {
			t.Fatalf("n=%d write: %v", n, err)
		}
		_ = app.SetReadDeadline(time.Now().Add(3 * time.Second))
		got := make([]byte, maxDatagram)
		r, err := app.Read(got)
		if err != nil {
			t.Fatalf("n=%d read: %v", n, err)
		}
		if !bytes.Equal(got[:r], msg) {
			t.Fatalf("n=%d echo mismatch: got %d bytes", n, r)
		}
	}
}

func TestMeshWaysOrder(t *testing.T) {
	owner := mesh.NewOwner()
	names := []string{"self", "a-slow", "b-fast", "c-mid", "dst"}
	keys := make([]mesh.Key, len(names))
	ids := make([]mesh.ID, len(names))
	certs := make([][]byte, len(names))
	for i, name := range names {
		keys[i] = mesh.NewKey()
		ids[i] = keys[i].Public().ID()
		raw, err := owner.Sign(mesh.Cert{
			Rank:   uint32(i + 1),
			Serial: 1,
			Can:    mesh.Serves,
			Key:    keys[i].Public(),
			Name:   name,
		})
		if err != nil {
			t.Fatal(err)
		}
		certs[i] = raw
	}
	newMap := func(i int) *mesh.Map {
		m, err := mesh.New(owner.Net(), keys[i], certs...)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	t0 := time.Unix(1_700_000_000, 0)
	selfMap := newMap(0)
	direct := map[mesh.ID]*nodeSession{}
	nameOf := map[netip.AddrPort]string{}
	relays := []struct {
		idx int
		rtt time.Duration
	}{
		{1, 1200 * time.Millisecond}, // two-hop cost 2400 ms (> math.MaxInt32 ns above fast)
		{2, 20 * time.Millisecond},   // two-hop cost 40 ms
		{3, 500 * time.Millisecond},  // two-hop cost 1000 ms
	}
	for _, r := range relays {
		id := ids[r.idx]
		direct[id] = &nodeSession{}
		nameOf[byWay(id)] = names[r.idx]
		selfMap.Up(id, t0)
		selfMap.Measured(mesh.Link{To: id, RTT: r.rtt}, t0)

		rm := newMap(r.idx)
		rm.Up(ids[4], t0)
		rm.Measured(mesh.Link{To: ids[4], RTT: r.rtt}, t0)
		rm.Due(t0, func(mesh.ID) int { return 1200 })
		for _, msg := range rm.All() {
			if _, err := selfMap.Add(msg, t0); err != nil {
				t.Fatal(err)
			}
		}
	}
	selfMap.Due(t0, func(mesh.ID) int { return 1200 })

	x := &Mesh{m: selfMap}
	x.direct.Store(&direct)

	got := x.ways(ids[4])
	want := []netip.AddrPort{byWay(ids[2]), byWay(ids[3])}
	if !slices.Equal(got, want) {
		label := func(ps []netip.AddrPort) []string {
			out := make([]string, len(ps))
			for i, p := range ps {
				out[i] = nameOf[p]
			}
			return out
		}
		t.Fatalf("ways() = %v, want %v", label(got), label(want))
	}
}
