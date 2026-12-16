// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// datagramFlow opens a stream for datagrams and returns both ends of it.
func datagramFlow(t *testing.T, cl, sv *Conn) (*Stream, *Stream) {
	t.Helper()
	s, err := cl.Open("udp:x:1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SendDatagram([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	ss := accept(t, sv, 3*time.Second)
	if ss.Addr() != "udp:x:1" {
		t.Fatalf("accepted %q", ss.Addr())
	}
	_ = ss.SetReadDeadline(time.Now().Add(3 * time.Second))
	if p, err := ss.ReadDatagram(); err != nil || string(p) != "hello" {
		t.Fatalf("first datagram %q, %v", p, err)
	}
	return s, ss
}

// sendNumbered sends n datagrams of size bytes, numbered, every gap.
func sendNumbered(t *testing.T, s *Stream, n, size int, gap time.Duration) {
	t.Helper()
	for i := 0; i < n; i++ {
		p := make([]byte, size)
		binary.BigEndian.PutUint32(p, uint32(i))
		if err := s.SendDatagram(p); err != nil {
			t.Fatalf("datagram %d: %v", i, err)
		}
		time.Sleep(gap)
	}
}

// readNumbered reads datagrams, from now on, until quiet for wait once the
// returned func is called, which says which numbers came and how often each.
func readNumbered(ss *Stream, wait time.Duration) func() map[uint32]int {
	got := map[uint32]int{}
	done := make(chan struct{})
	sending := make(chan struct{})
	go func() {
		defer close(done)
		for {
			d := time.Hour
			select {
			case <-sending:
				d = wait
			default:
			}
			_ = ss.SetReadDeadline(time.Now().Add(d))
			p, err := ss.ReadDatagram()
			if err != nil {
				select {
				case <-sending:
					return
				default:
					continue
				}
			}
			if len(p) >= 4 {
				got[binary.BigEndian.Uint32(p)]++
			}
		}
	}()
	return func() map[uint32]int {
		close(sending)
		_ = ss.SetReadDeadline(time.Now().Add(wait))
		<-done
		return got
	}
}

// Datagrams arrive once each, as sent, on a path that loses none; and the
// first one, which went before the stream's opening had been read, is there
// for whoever accepts it.
func TestDatagramsArrive(t *testing.T) {
	cl, sv, _, _ := pair(t, pathSpec{rate: 40e6 / 8, delay: 20 * time.Millisecond, queueLimit: 50 * time.Millisecond}, nil)
	s, ss := datagramFlow(t, cl, sv)
	read := readNumbered(ss, 300*time.Millisecond)
	sendNumbered(t, s, 200, 1000, time.Millisecond)
	got := read()
	if len(got) != 200 {
		c, v := cl.Stats(), sv.Stats()
		t.Fatalf("%d of 200 datagrams arrived; sender: sent %d, dropped %d (too old or queue full), lost %d packets; receiver: received %d, overrun %d",
			len(got), c.DatagramsSent, c.DatagramsDropped, c.Lost, v.DatagramsRecv, v.DatagramsOverrun)
	}
	for i, n := range got {
		if n != 1 {
			t.Fatalf("datagram %d arrived %d times", i, n)
		}
	}
}

// Lost, a datagram is not sent again: on a path losing a fifth of its packets
// about a fifth do not arrive, and none arrives twice. With tail repairs, some
// of the packets at the ends of bursts are rebuilt.
func TestLostDatagramsAreNotSentAgain(t *testing.T) {
	for _, repair := range []bool{false, true} {
		cl, sv, up, _ := pair(t, pathSpec{rate: 40e6 / 8, delay: 20 * time.Millisecond, loss: 0.2, queueLimit: 50 * time.Millisecond},
			func(c *Config) { c.TailRepair = repair })
		s, ss := datagramFlow(t, cl, sv)
		read := readNumbered(ss, 300*time.Millisecond)
		// Bursts of five, 30 ms apart: each burst's end is a tail.
		for b := 0; b < 60; b++ {
			for i := 0; i < 5; i++ {
				p := make([]byte, 600)
				binary.BigEndian.PutUint32(p, uint32(b*5+i))
				_ = s.SendDatagram(p)
			}
			time.Sleep(30 * time.Millisecond)
		}
		got := read()
		for i, n := range got {
			if n != 1 {
				t.Fatalf("repair %v: datagram %d arrived %d times", repair, i, n)
			}
		}
		up.mu.Lock()
		sent := up.sent
		up.mu.Unlock()
		st := cl.Stats()
		t.Logf("repair %v: %d of 300 datagrams arrived; %d packets sent, %d found lost, %d rebuilt at the far end",
			repair, len(got), sent, st.Lost, sv.Stats().TailRebuilt)
		if !repair && (len(got) < 200 || len(got) > 270) {
			t.Fatalf("%d of 300 arrived on a path losing a fifth, nothing sent again", len(got))
		}
		// The loss estimate is still rising this early, and the repairs are
		// sized by it: some are rebuilt, not all.
		if rebuilt := sv.Stats().TailRebuilt; repair && rebuilt == 0 {
			t.Fatalf("with tail repairs, nothing rebuilt (%d of 300 arrived)", len(got))
		}
	}
}

// Datagrams wait a short while only: sent far faster than the path takes them,
// most are dropped before they go -- what a router's short queue would do --
// and those that arrive came soon after they were sent.
func TestDatagramsDoNotQueue(t *testing.T) {
	cl, sv, _, _ := pair(t, pathSpec{rate: 2e6 / 8, delay: 20 * time.Millisecond, queueLimit: 50 * time.Millisecond}, nil)
	s, ss := datagramFlow(t, cl, sv)
	read := readNumbered(ss, 300*time.Millisecond)
	start := time.Now()
	sendNumbered(t, s, 2000, 1000, 0) // 2 MB at once into 2 Mbit/s
	got := read()
	took := time.Since(start)
	st := cl.Stats()
	t.Logf("2000 sent at once into 2 Mbit/s: %d arrived over %v, %d dropped", len(got), took.Round(time.Millisecond), st.DatagramsDropped)
	if st.DatagramsDropped < 1000 || len(got) > 1000 {
		t.Fatalf("%d dropped, %d arrived: datagrams queued", st.DatagramsDropped, len(got))
	}
	if took > 2*time.Second {
		t.Fatalf("what was sent at once took %v to arrive", took)
	}
}

// A datagram no packet can hold is refused at once.
func TestDatagramTooLarge(t *testing.T) {
	cl, _, _, _ := pair(t, pathSpec{rate: 40e6 / 8, delay: 5 * time.Millisecond}, nil)
	s, _ := cl.Open("udp:x:1")
	if err := s.SendDatagram(make([]byte, cl.MaxDatagram()+1)); !errors.Is(err, ErrDatagramTooLarge) {
		t.Fatalf("err %v", err)
	}
	if err := s.SendDatagram(make([]byte, cl.MaxDatagram())); err != nil {
		t.Fatalf("the largest datagram allowed: %v", err)
	}
}

// An ACK that already sits in the packet must neither make fillDatagrams drop
// a legal datagram as "too large for any packet" nor let a riding delayed ACK
// abort sendPacket with sent=false while leaving the datagram queued.
func TestDatagramNotDroppedOrStalledByACK(t *testing.T) {
	setup := func(t *testing.T, ranges int) (*Conn, *Stream, *int, *[][]byte) {
		t.Helper()
		var sent [][]byte
		maxPkt := 1300
		c := newConn(Config{
			Client:    true,
			MaxPacket: func() int { return maxPkt },
			Send:      func(p []byte) error { sent = append(sent, append([]byte(nil), p...)); return nil },
		})
		s, err := c.Open("udp:x:1")
		if err != nil {
			t.Fatal(err)
		}
		s.openSent, s.openAcked = true, true
		for i := 0; i < ranges; i++ {
			pn := uint64(1 + i*2)
			c.recvd.add(pn, pn+1)
		}
		c.largestRecv = uint64(1 + (ranges-1)*2)
		c.largestAt = time.Now()
		return c, s, &maxPkt, &sent
	}

	t.Run("ackNow_squeeze", func(t *testing.T) {
		// Immediate ACK leaving 64 B (<= datagramOverhead) must push MaxDatagram()
		// to the next packet rather than dropping it as too large for any packet.
		c, s, _, sent := setup(t, 30)
		if err := s.SendDatagram(make([]byte, c.MaxDatagram())); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		c.largestAt = now
		c.ackNow = true
		c.sendAll(now)
		c.publish()
		if st := c.Stats(); st.DatagramsDropped != 0 || len(c.dgOut) != 1 || len(*sent) != 1 {
			t.Fatalf("ackNow squeeze: sent=%d dgDrop=%d qLen=%d, want 1 / 0 / 1", len(*sent), st.DatagramsDropped, len(c.dgOut))
		}
	})

	t.Run("ackDue_ride_large_ack", func(t *testing.T) {
		// Riding delayed ACK larger than datagramOverhead must yield to the
		// datagram instead of aborting sendPacket with sent=false (leaving
		// nextDeadline == 0 while the datagram stays queued).
		c, s, _, sent := setup(t, 32)
		if err := s.SendDatagram(make([]byte, c.MaxDatagram())); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		c.largestAt = now
		c.ackNow = false
		c.ackDue = now.Add(10 * time.Millisecond)
		c.sendAll(now)
		c.publish()
		if st := c.Stats(); st.DatagramsSent != 1 || st.DatagramsDropped != 0 || len(c.dgOut) != 0 || len(*sent) != 1 {
			t.Fatalf("ackDue ride: sent=%d dgSent=%d dgDrop=%d qLen=%d nextDeadline=%v, want 1 / 1 / 0 / 0",
				len(*sent), st.DatagramsSent, st.DatagramsDropped, len(c.dgOut), c.nextDeadline(now))
		}
	})

	t.Run("ping_keeps_riding_ack", func(t *testing.T) {
		// Without queued datagrams, a riding delayed ACK must still ride on PING.
		c, _, _, sent := setup(t, 32)
		now := time.Now()
		c.largestAt = now
		c.ackDue = now.Add(10 * time.Millisecond)
		c.pingDue = true
		c.sendAll(now)
		if len(*sent) != 1 {
			t.Fatalf("ping with riding ACK: sent=%d, want 1", len(*sent))
		}
		_, frames, err := parsePacket((*sent)[0])
		if err != nil {
			t.Fatal(err)
		}
		var sawAck, sawPing bool
		for _, f := range frames {
			sawAck = sawAck || f.typ == fAck
			sawPing = sawPing || f.typ == fPing
		}
		if !sawAck || !sawPing {
			t.Fatalf("ping packet frames: sawAck=%v sawPing=%v, want both true", sawAck, sawPing)
		}
	})

	t.Run("shrunk_max_packet", func(t *testing.T) {
		// If MaxPacket shrinks below what a bare packet can hold, drop it.
		c, s, maxPkt, sent := setup(t, 1)
		if err := s.SendDatagram(make([]byte, c.MaxDatagram())); err != nil {
			t.Fatal(err)
		}
		*maxPkt = 600
		c.sendAll(time.Now())
		c.publish()
		if st := c.Stats(); st.DatagramsDropped != 1 || len(c.dgOut) != 0 || len(*sent) != 0 {
			t.Fatalf("shrunk MaxPacket: sent=%d dgDrop=%d qLen=%d, want 0 / 1 / 0", len(*sent), st.DatagramsDropped, len(c.dgOut))
		}
	})
}
