// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/link"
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
