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

func dataLinks(t testing.TB) (*link.Link, *link.Link) {
	t.Helper()
	key := bytes.Repeat([]byte{1}, 32)
	i, err := crypto.NewHybridInitiator(key)
	if err != nil {
		t.Fatal(err)
	}
	h, err := i.Init(176)
	if err != nil {
		t.Fatal(err)
	}
	answer, server, _, err := crypto.NewResponder(key).AcceptHybrid(h, -1, 200)
	if err != nil {
		t.Fatal(err)
	}
	client, err := i.Finish(answer)
	if err != nil {
		t.Fatal(err)
	}
	newLink := func(s *crypto.Session) *link.Link {
		l, err := link.New(s, sizing.Window{}, 1400, sizing.Auto)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	return newLink(client), newLink(server)
}

func BenchmarkEncodeData(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{{"small", 64}, {"large", 1200}, {"split", 4096}} {
		b.Run(tc.name, func(b *testing.B) {
			l, _ := dataLinks(b)
			p := make([]byte, tc.size)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := l.Encode(p); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestDataBuffers(t *testing.T) {
	send, recv := dataLinks(t)
	input := bytes.Repeat([]byte{42}, 1200)
	want := bytes.Clone(input)
	packets, err := send.Encode(input)
	if err != nil || len(packets) != 1 || !bytes.Equal(input, want) {
		t.Fatalf("encode: %d packets, err %v, input unchanged %v", len(packets), err, bytes.Equal(input, want))
	}
	clear(input)
	events, err := recv.DecodeInto(nil, packets[0], time.Now())
	clear(packets[0])
	if err != nil || len(events) != 1 || events[0].Type != link.EventData || !bytes.Equal(events[0].Data, want) {
		t.Fatalf("data did not survive buffer reuse: %v", err)
	}
}
