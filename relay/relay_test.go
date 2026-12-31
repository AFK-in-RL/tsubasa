// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/mimic"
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

// tlsReplyWire runs the real server handshake, then changes only its TCP segment
// boundaries. It uses no sockets and preserves each segment's stream offset.
type tlsReplyWire struct {
	acc      *mimic.SegAcceptor
	most     int
	pieces   []tlsReplyPiece
	at       int
	deadline time.Time
	server   *crypto.Session
	first    int
	change   func([]tlsReplyPiece) []tlsReplyPiece
	retry    []tlsReplyPiece
}

type tlsReplyPiece struct {
	at int
	b  []byte
}

func (w *tlsReplyWire) Say(ds [][]byte) error {
	at := 0
	for _, d := range ds {
		o := w.acc.Offer(mimic.SegFrom{Addr: netip.MustParseAddrPort("127.0.0.1:40000"), At: at, Most: w.most}, d, -1)
		at += len(d)
		if o.Verdict != mimic.SegAnswered {
			continue
		}
		w.server, w.first = o.Session, len(o.Out[0])
		pos := 0
		for _, out := range o.Out {
			for len(out) > 0 {
				n := min(len(out), w.most)
				w.pieces = append(w.pieces, tlsReplyPiece{pos, bytes.Clone(out[:n])})
				pos, out = pos+n, out[n:]
			}
		}
		w.retry = slices.Clone(w.pieces)
		if w.change != nil {
			w.pieces = w.change(w.pieces)
		}
	}
	return nil
}

func (w *tlsReplyWire) Again([][]byte) error {
	w.pieces = append(w.pieces, w.retry...)
	w.retry = nil
	return nil
}
func (w *tlsReplyWire) Arrived()                    {}
func (w *tlsReplyWire) Ahead() bool                 { return false }
func (w *tlsReplyWire) At() int                     { return w.at }
func (w *tlsReplyWire) RTT() time.Duration          { return time.Millisecond }
func (w *tlsReplyWire) Close() error                { return nil }
func (w *tlsReplyWire) Write(b []byte) (int, error) { return len(b), nil }
func (w *tlsReplyWire) SetReadDeadline(t time.Time) error {
	w.deadline = t
	return nil
}
func (w *tlsReplyWire) Read(b []byte) (int, error) {
	if len(w.pieces) == 0 {
		time.Sleep(max(0, time.Until(w.deadline)))
		return 0, os.ErrDeadlineExceeded
	}
	p := w.pieces[0]
	w.pieces, w.at = w.pieces[1:], p.at
	return copy(b, p.b), nil
}

func TestTLSLookSmallMSS(t *testing.T) {
	changes := []struct {
		name string
		f    func([]tlsReplyPiece) []tlsReplyPiece
	}{
		{"as-written", nil},
		{"coalesced", func(ps []tlsReplyPiece) []tlsReplyPiece {
			var b []byte
			for _, p := range ps {
				b = append(b, p.b...)
			}
			return []tlsReplyPiece{{0, b}}
		}},
		{"reversed", func(ps []tlsReplyPiece) []tlsReplyPiece { slices.Reverse(ps); return ps }},
		{"duplicates", func(ps []tlsReplyPiece) (out []tlsReplyPiece) {
			for _, p := range ps {
				out = append(out, p, p)
			}
			return out
		}},
		{"overlap", func(ps []tlsReplyPiece) []tlsReplyPiece {
			var b []byte
			for _, p := range ps {
				b = append(b, p.b...)
			}
			end := min(len(b), mimic.TLSSegment)
			return []tlsReplyPiece{{900, b[900:end]}, {0, b[:1000]}, {600, b[600:end]}}
		}},
		{"byte-by-byte", func(ps []tlsReplyPiece) (out []tlsReplyPiece) {
			for _, p := range ps {
				for i := range p.b {
					out = append(out, tlsReplyPiece{p.at + i, p.b[i : i+1]})
				}
			}
			return out
		}},
		{"lost-head", func(ps []tlsReplyPiece) []tlsReplyPiece { return ps[1:] }},
		{"damaged-then-retransmitted", func(ps []tlsReplyPiece) []tlsReplyPiece {
			ps[0].b = bytes.Clone(ps[0].b)
			ps[0].b[0] ^= 1
			return ps
		}},
	}
	for _, most := range []int{536, 1200, 1260, 1282, 1290, 1300, 1399, 1400, 1460} {
		for _, returns := range []bool{false, true} {
			for _, change := range changes {
				t.Run(fmt.Sprintf("%d/returns=%v/%s", most, returns, change.name), func(t *testing.T) {
					psk := bytes.Repeat([]byte{0x42}, 32)
					w := &tlsReplyWire{acc: mimic.NewSegAcceptor(mimic.NewServer([][]byte{psk}, mimic.DefaultShape), nil), most: most, change: change.f}
					got, _, err := handshakeSegments(w, Config{PSK: psk, Transport: "faketcp", Look: "quic", LookName: "example.com", returns: returns}, nil, 100*time.Millisecond)
					if err != nil {
						t.Fatalf("MSS %d, first server write %d bytes: %v", most, w.first, err)
					}
					if w.server == nil || got.ID() != w.server.ID() {
						t.Fatal("client and server did not agree on a session")
					}
					msg := []byte("authenticated traffic after a split handshake")
					opened, err := w.server.Open(got.Seal(msg))
					if err != nil || !bytes.Equal(opened, msg) {
						t.Fatalf("client to server: %q, %v", opened, err)
					}
					opened, err = got.Open(w.server.Seal(msg))
					if err != nil || !bytes.Equal(opened, msg) {
						t.Fatalf("server to client: %q, %v", opened, err)
					}
				})
			}
		}
	}
}

func TestTLSLookRejectsDamagedReply(t *testing.T) {
	psk := bytes.Repeat([]byte{0x42}, 32)
	w := &tlsReplyWire{acc: mimic.NewSegAcceptor(mimic.NewServer([][]byte{psk}, mimic.DefaultShape), nil), most: 1260}
	w.change = func(ps []tlsReplyPiece) []tlsReplyPiece {
		// Within the authenticated reply, beyond the ServerHello and CCS.
		ps[0].b[1250] ^= 1
		w.retry = nil
		return ps
	}
	got, _, err := handshakeSegments(w, Config{PSK: psk, Transport: "faketcp", Look: "quic", LookName: "example.com"}, nil, 40*time.Millisecond)
	if got != nil || err == nil {
		t.Fatal("damaged reply was accepted")
	}
}

func TestTLSLookReplyLayouts(t *testing.T) {
	psk := bytes.Repeat([]byte{0x42}, 32)
	for _, most := range []int{1260, 1300, 1400} {
		for _, records := range [][]int{{64, 3000}, {20, 64, 3000}, {20, 20, 3000}} {
			t.Run(fmt.Sprintf("%d/%v", most, records), func(t *testing.T) {
				s := mimic.NewServer([][]byte{psk}, mimic.DefaultShape)
				s.SetTLSFlights("example.com", []mimic.TLSFlight{{Suite: mimic.SuiteAES128GCMSHA256, Records: records}})
				w := &tlsReplyWire{acc: mimic.NewSegAcceptor(s, nil), most: most}
				w.change = func(ps []tlsReplyPiece) []tlsReplyPiece {
					var b []byte
					for _, p := range ps {
						b = append(b, p.b...)
					}
					// Split every record header, with later bytes arriving first.
					var out []tlsReplyPiece
					for i := range b {
						out = append(out, tlsReplyPiece{i, b[i : i+1]})
					}
					slices.Reverse(out)
					return out
				}
				got, _, err := handshakeSegments(w, Config{PSK: psk, Transport: "faketcp", Look: "quic", LookName: "example.com"}, nil, 100*time.Millisecond)
				if err != nil || got == nil || w.server == nil || got.ID() != w.server.ID() {
					t.Fatalf("handshake with records %v: %v", records, err)
				}
			})
		}
	}
}

func TestTLSLookAuthenticatedRefusal(t *testing.T) {
	psk := bytes.Repeat([]byte{0x42}, 32)
	s := mimic.NewServer([][]byte{psk}, mimic.DefaultShape)
	s.Responder().Speak(crypto.Version+1, crypto.Version+1)
	w := &tlsReplyWire{acc: mimic.NewSegAcceptor(s, nil), most: 1260}
	got, _, err := handshakeSegments(w, Config{PSK: psk, Transport: "faketcp", Look: "quic", LookName: "example.com"}, nil, 100*time.Millisecond)
	var refusal *crypto.VersionError
	if got != nil || !errors.As(err, &refusal) {
		t.Fatalf("authenticated refusal became %v (session %v)", err, got)
	}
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
