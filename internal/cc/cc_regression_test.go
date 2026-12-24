// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package cc

import (
	"testing"
	"time"
)

// TestTagRingGrowsDuringMixedHighBDPRecovery verifies that alternating data and
// filler packets beyond the initial 2048-entry tag ring grow the tag ring rather
// than overwriting active tags and stalling Careful Resume validation.
func TestTagRingGrowsDuringMixedHighBDPRecovery(t *testing.T) {
	for _, n := range []int{2049, 4096} {
		p := newPath()
		e := p.e
		e.Resume(Resume{Bandwidth: 80e6, MinRTT: 100 * msec})
		e.OnSend(1, 64, p.base, true)
		p.sentAt[1], p.size[1] = 0, 64
		p.ack(1, 50*msec, 0, 50*msec)
		e.Offer(10<<20, p.base.Add(100*msec))

		total := uint64(64)
		for i := 1; i <= n; i++ {
			f := i%2 == 0
			size := 1200
			if f {
				size = 64
			}
			e.OnSend(uint64(i+1), size, p.base.Add(100*msec+time.Duration(i)*20*time.Microsecond), f)
			total += uint64(size)
		}
		e.Offer(10<<20, p.base.Add(200*msec))
		for j := 1; j <= n; j++ {
			if j%8 != 0 && j != n {
				continue
			}
			c := uint64(j + 1)
			at := 100*msec + time.Duration(j)*20*time.Microsecond
			e.OnAck(Ack{
				Ctr:     c,
				Number:  c,
				Packets: c,
				Bytes:   uint64(64 + (j+1)/2*1200 + j/2*64),
				RecvAt:  at + 50*msec + receiverClockAhead,
			}, p.base.Add(at+100*msec))
		}
		for i := 1; i <= 100; i++ {
			at := time.Duration(300+i*110) * msec
			e.Offer(10<<20, p.base.Add(at))
			c := uint64(n + i + 1)
			e.OnSend(c, 1200, p.base.Add(at), false)
			total += 1200
			e.OnAck(Ack{
				Ctr:     c,
				Number:  c,
				Packets: c,
				Bytes:   total,
				RecvAt:  at + 50*msec + receiverClockAhead,
			}, p.base.Add(at+100*msec))
		}
		if e.rate.cr.state != crDone || e.rate.hold || e.View().InFlight != 0 {
			t.Fatalf("n=%d: recovery incomplete: state=%v hold=%v inFlight=%d",
				n, e.rate.cr.state, e.rate.hold, e.View().InFlight)
		}
	}
}

// TestCarefulResumeTimesOutWithoutAck verifies that a Careful Resume stuck in
// validating state exits conservatively if no acks arrive within max(2*minRTT, 200ms).
func TestCarefulResumeTimesOutWithoutAck(t *testing.T) {
	p := newPath()
	p.e.Resume(Resume{Bandwidth: 10e6, MinRTT: 80 * msec})
	p.e.OnSend(1, 64, p.base, true)
	p.sentAt[1], p.size[1] = 0, 64
	p.ack(1, 40*msec, 0, 40*msec)
	p.e.Offer(1<<20, p.base.Add(80*msec))
	p.e.rate.cr.state = crValidating
	p.e.rate.cr.valAt = p.base.Add(80 * msec)
	p.e.rate.crCheckTimeout(p.base.Add(400 * msec))
	if p.e.rate.cr.state != crDone {
		t.Fatalf("expected Careful Resume to exit after timeout, still in state %v", p.e.rate.cr.state)
	}
}

func BenchmarkSpan(b *testing.B) {
	e := New()
	now := time.Unix(1000, 0)
	for i := uint64(1); i <= 8; i++ {
		e.OnSend(i, 1200, now, false)
	}
	a := Ack{Ctr: 8, Number: 8, Packets: 8, Bytes: 9600}
	b.ReportAllocs()
	for b.Loop() {
		e.span(a)
	}
}
