// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	rstream "github.com/AFK-in-RL/tsubasa/internal/stream"
	"github.com/AFK-in-RL/tsubasa/link"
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

func newTestLinkPair(tb testing.TB, policy sizing.Policy) (cli, srv *link.Link) {
	tb.Helper()
	psk := crypto.DerivePSK("test-link-planone-psk")
	i, err := crypto.NewInitiator(psk)
	if err != nil {
		tb.Fatal(err)
	}
	r := crypto.NewResponder(psk)
	i.Announce(crypto.Cap312)
	r.Announce(crypto.Cap312)
	hello, err := i.Hello()
	if err != nil {
		tb.Fatal(err)
	}
	resp, ssrv, err := r.Accept(hello)
	if err != nil {
		tb.Fatal(err)
	}
	scli, err := i.Finish(resp)
	if err != nil {
		tb.Fatal(err)
	}
	win := sizing.Window{Lo: 312, Hi: 532}
	cli, err = link.New(scli, win, 1452, policy)
	if err != nil {
		tb.Fatal(err)
	}
	srv, err = link.New(ssrv, win, 1452, policy)
	if err != nil {
		tb.Fatal(err)
	}
	return cli, srv
}

func TestLinkPlanOneAndShortEscalation(t *testing.T) {
	cli, srv := newTestLinkPair(t, sizing.Auto)
	if !cli.Whole(100) || !cli.Whole(400) || cli.Whole(1452) {
		t.Fatalf("unexpected Whole results: 100=%v 400=%v 1452=%v", cli.Whole(100), cli.Whole(400), cli.Whole(1452))
	}
	cliSplit, _ := newTestLinkPair(t, sizing.Split)
	if cliSplit.Whole(400) {
		t.Fatalf("Whole(400) under Split policy = true, want false")
	}

	now := time.Now()
	small := bytes.Repeat([]byte{0x11}, 100)
	firstWire, err := cli.AppendStream(nil, 0, 7, small, false, now)
	if err != nil {
		t.Fatalf("first AppendStream: %v", err)
	}
	// Exchange token 7 both ways so cli.streamHdr(7) switches to the short form,
	// and flush the first piggybacked link report before checking wire length.
	if _, err := srv.Decode(firstWire); err != nil {
		t.Fatalf("srv Decode first: %v", err)
	}
	reply, err := srv.AppendStream(nil, 0, 7, small, false, now)
	if err != nil {
		t.Fatalf("srv AppendStream: %v", err)
	}
	if _, err := cli.Decode(reply); err != nil {
		t.Fatalf("cli Decode: %v", err)
	}
	if _, err := cli.AppendStream(nil, 0, 7, small, false, now); err != nil {
		t.Fatalf("flush report AppendStream: %v", err)
	}
	shortWire, err := cli.AppendStream(nil, 0, 7, small, false, now)
	if err != nil {
		t.Fatalf("short AppendStream: %v", err)
	}
	if len(shortWire) != len(firstWire)-5 {
		t.Fatalf("short wire len = %d, want %d (first %d - 5)", len(shortWire), len(firstWire)-5, len(firstWire))
	}
	// In-window payload must escalate from short to long padded header (533 B).
	inWin := bytes.Repeat([]byte{0x22}, 400)
	paddedWire, err := cli.AppendStream(nil, 0, 7, inWin, false, now)
	if err != nil {
		t.Fatalf("padded AppendStream: %v", err)
	}
	if len(paddedWire) != 533 {
		t.Fatalf("in-window wire len = %d, want 533", len(paddedWire))
	}
	for _, tc := range []struct {
		wire []byte
		want []byte
	}{{shortWire, small}, {paddedWire, inWin}} {
		evs, err := srv.Decode(tc.wire)
		if err != nil || len(evs) == 0 || evs[0].Type != link.EventStream || evs[0].Token != 7 || !bytes.Equal(evs[0].Data, tc.want) {
			t.Fatalf("Decode stream (%d B): evs=%+v err=%v", len(tc.wire), evs, err)
		}
	}
}

func BenchmarkLinkWhole(b *testing.B) {
	cli, _ := newTestLinkPair(b, sizing.Auto)
	b.ReportAllocs()
	for b.Loop() {
		if !cli.Whole(1200) {
			b.Fatal("expected Whole(1200)")
		}
	}
}

func BenchmarkLinkAppendStream(b *testing.B) {
	cli, srv := newTestLinkPair(b, sizing.Auto)
	pkt := bytes.Repeat([]byte{0x42}, 1400)
	dst := make([]byte, 0, 1500)
	now := time.Now()
	reply, err := srv.AppendStream(nil, 0, 1, pkt[:16], false, now)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := cli.Decode(reply); err != nil {
		b.Fatal(err)
	}
	if dst, err = cli.AppendStream(dst[:0], 0, 1, pkt, false, now); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if dst, err = cli.AppendStream(dst[:0], 0, 1, pkt, false, now); err != nil {
			b.Fatal(err)
		}
	}
}

type testWire struct {
	ch     chan []byte
	repeat []byte
	closed chan struct{}
	once   sync.Once
}

func newTestWire(buf int, repeat []byte) *testWire {
	var ch chan []byte
	if buf > 0 {
		ch = make(chan []byte, buf)
	}
	return &testWire{ch: ch, repeat: repeat, closed: make(chan struct{})}
}

func (w *testWire) Read(p []byte) (int, error) {
	if w.repeat != nil {
		select {
		case <-w.closed:
			return 0, net.ErrClosed
		default:
			return copy(p, w.repeat), nil
		}
	}
	select {
	case b := <-w.ch:
		return copy(p, b), nil
	case <-w.closed:
		return 0, net.ErrClosed
	}
}

func (w *testWire) Write(p []byte) (int, error)       { return len(p), nil }
func (w *testWire) SetReadDeadline(t time.Time) error { return nil }
func (w *testWire) Close() error                      { w.once.Do(func() { close(w.closed) }); return nil }

func TestMultiWireFanRead(t *testing.T) {
	p0 := bytes.Repeat([]byte{0xaa}, 1200)
	p1 := bytes.Repeat([]byte{0xbb}, 700)
	buf := make([]byte, maxDatagram)

	// Verify take copies both full and truncated payloads.
	var standalone multiWire
	raw := make([]byte, maxDatagram)
	copy(raw, p1)
	if got := standalone.take(buf, multiRead{bp: &raw, n: len(p1)}); got != len(p1) || !bytes.Equal(buf[:got], p1) {
		t.Fatalf("take = %d bytes, want %d", got, len(p1))
	}
	rawShort := make([]byte, maxDatagram)
	copy(rawShort, p1)
	short := make([]byte, 32)
	if got := standalone.take(short, multiRead{bp: &rawShort, n: len(p1)}); got != len(short) || !bytes.Equal(short, p1[:len(short)]) {
		t.Fatalf("truncated take = %d bytes, want %d", got, len(short))
	}

	w0, w1 := newTestWire(8, nil), newTestWire(8, nil)
	mw := newMultiWire(w0, []wireConn{w1})
	defer mw.Close()

	w0.ch <- p0
	w1.ch <- p1

	seen := [2]bool{}
	for range 2 {
		n, err := mw.Read(buf)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		switch {
		case n == len(p0) && bytes.Equal(buf[:n], p0):
			seen[0] = true
		case n == len(p1) && bytes.Equal(buf[:n], p1):
			seen[1] = true
		default:
			t.Fatalf("unexpected payload of %d bytes", n)
		}
	}
	if !seen[0] || !seen[1] {
		t.Fatalf("expected packets from both paths, got %v", seen)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func BenchmarkMultiWireFanRead(b *testing.B) {
	src := bytes.Repeat([]byte{0x55}, 1400)
	w0, w1 := newTestWire(0, src), newTestWire(0, src)
	mw := newMultiWire(w0, []wireConn{w1})
	defer mw.Close()

	dst := make([]byte, maxDatagram)
	for range 512 {
		if _, err := mw.Read(dst); err != nil {
			b.Fatalf("warmup Read: %v", err)
		}
	}

	b.ReportAllocs()
	for b.Loop() {
		got, err := mw.Read(dst)
		if err != nil || got != len(src) {
			b.Fatalf("Read: got %d err %v", got, err)
		}
	}
}

func BenchmarkMultiWireTake(b *testing.B) {
	w0, w1 := newTestWire(1, nil), newTestWire(1, nil)
	mw := newMultiWire(w0, []wireConn{w1})
	defer mw.Close()

	dst := make([]byte, maxDatagram)
	src := bytes.Repeat([]byte{0x55}, 1400)
	bp := multiReadPool.Get().(*[]byte)
	multiReadPool.Put(bp)

	b.ReportAllocs()
	for b.Loop() {
		bp := multiReadPool.Get().(*[]byte)
		n := copy(*bp, src)
		mw.in <- multiRead{bp, n}
		got, err := mw.Read(dst)
		if err != nil || got != n {
			b.Fatalf("Read: got %d err %v", got, err)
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

func TestDatagramBatchPartialFallbackNoDup(t *testing.T) {
	setup := func(t *testing.T) (*Server, *Client, *net.UDPConn, DatagramFlow) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		cfg := Config{
			PSK:     crypto.DerivePSK("datagram batch partial fallback test key"),
			Streams: true,
			Win:     sizing.Window{Lo: 312, Hi: 1452},
			MaxWire: 1452,
			Policy:  sizing.PadUp,
			Idle:    30 * time.Second,
			FEC:     FECConfig{Enabled: true, HARQ: true},
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
		target := udpListen(t)
		t.Cleanup(func() { _ = target.Close() })
		srvConn := udpListen(t)
		t.Cleanup(func() { _ = srvConn.Close() })
		srv := NewServer(srvConn, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}, cfg)
		srv.udpDial = func(_ context.Context, _ string) (net.Conn, error) {
			return net.DialUDP("udp", nil, target.LocalAddr().(*net.UDPAddr))
		}
		go srv.Run(ctx)

		localConn := udpListen(t)
		t.Cleanup(func() { _ = localConn.Close() })
		cli := NewClient(localConn, srvConn.LocalAddr().(*net.UDPAddr), cfg, 0)
		if err := cli.Start(ctx); err != nil {
			t.Fatalf("client start: %v", err)
		}
		flow, err := cli.OpenUDP("example.invalid:1234")
		if err != nil {
			t.Fatalf("OpenUDP: %v", err)
		}
		t.Cleanup(func() { _ = flow.Close() })
		return srv, cli, target, flow
	}

	p0 := bytes.Repeat([]byte("A"), 100) // < Win.Lo: sent directly via tunnel
	p1 := make([]byte, 400)              // inside [312, 1452]: fails PadUp datagramOf
	p2 := bytes.Repeat([]byte("C"), 100) // < Win.Lo: delivered via stream fallback

	collectPair := func(t *testing.T, read func(time.Time) ([]byte, error)) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		got0, got2 := 0, 0
		for {
			until := deadline
			if got0 > 0 && got2 > 0 {
				if quiet := time.Now().Add(50 * time.Millisecond); quiet.Before(until) {
					until = quiet
				}
			}
			p, err := read(until)
			if err != nil {
				if got0 == 1 && got2 == 1 && errors.Is(err, os.ErrDeadlineExceeded) {
					return
				}
				t.Fatalf("read err=%v (got p0=%d p2=%d)", err, got0, got2)
			}
			switch {
			case bytes.Equal(p, p0):
				got0++
			case bytes.Equal(p, p2):
				got2++
			default:
				t.Fatalf("unexpected payload of %d bytes", len(p))
			}
			if got0 > 1 || got2 > 1 {
				t.Fatalf("duplicate delivery: p0=%d p2=%d, want 1 and 1", got0, got2)
			}
		}
	}

	t.Run("padup_client_to_server", func(t *testing.T) {
		_, cli, target, flow := setup(t)
		before := cli.inPackets.Load()
		if err := flow.(*rstream.Stream).SendDatagrams([][]byte{p0, p1, p2}); !errors.Is(err, ErrDatagramTooLarge) {
			t.Fatalf("SendDatagrams err = %v, want ErrDatagramTooLarge", err)
		}
		// Prove p0 was consumed by the direct tunnel path (not full-batch fallback), before any reverse traffic.
		if delta := cli.inPackets.Load() - before; delta != uint64(len(p0)) {
			t.Fatalf("cli.inPackets delta = %d, want %d (direct prefix only)", delta, len(p0))
		}
		buf := make([]byte, maxDatagram)
		collectPair(t, func(dl time.Time) ([]byte, error) {
			_ = target.SetReadDeadline(dl)
			n, err := target.Read(buf)
			return buf[:n], err
		})
	})

	t.Run("padup_server_to_client", func(t *testing.T) {
		srv, _, _, flow := setup(t)
		var srvStream *rstream.Stream
		for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl) && srvStream == nil; {
			srv.flowMu.Lock()
			for f := range srv.flows {
				srvStream = f.str
				break
			}
			srv.flowMu.Unlock()
			if srvStream == nil {
				time.Sleep(5 * time.Millisecond)
			}
		}
		if srvStream == nil {
			t.Fatal("server UDP flow did not open")
		}
		if err := srvStream.SendDatagrams([][]byte{p0, p1, p2}); !errors.Is(err, ErrDatagramTooLarge) {
			t.Fatalf("server SendDatagrams err = %v, want ErrDatagramTooLarge", err)
		}
		collectPair(t, func(dl time.Time) ([]byte, error) {
			_ = flow.SetReadDeadline(dl)
			return flow.ReadDatagram()
		})
	})
}
