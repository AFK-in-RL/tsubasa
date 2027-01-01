// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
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

// One cut of a flow that the server began is no proof that this does not help: the next finds out at once, and those after it each
// after as long as it has been so, up to knockAgain.
func TestKnockCutIsTriedAgain(t *testing.T) {
	s, start, off := new(Sites), time.Now().Add(-time.Hour), atPort(byServer, 443)
	for _, c := range []struct{ after, rests time.Duration }{{0, 0}, {2 * time.Second, 2 * time.Second}, {5 * time.Second, 5 * time.Second}, {30 * time.Minute, knockAgain}} {
		fell, rests := start.Add(c.after), time.Duration(0)
		s.cut("kind", byServer, 443, 18, fell.Add(-time.Second), fell)
		if at, is := s.far("kind").Off[off]; is {
			rests = at.Add(knockAgain).Sub(fell)
		}
		if rests != c.rests {
			t.Errorf("cut %v after the first: not asked for during %v, want %v", c.after, rests, c.rests)
		}
	}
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
