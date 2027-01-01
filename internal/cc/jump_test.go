// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package cc

import (
	"testing"
	"time"
)

func TestJumpInitializesMinRTTState(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)

	t.Run("seeded-jump-first-ack-no-spurious-probe-rtt", func(t *testing.T) {
		e := NewAt(t0)
		e.Seed(60 * time.Millisecond)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
		e.Offer(1<<20, t0)

		e.OnSend(1, 1200, t0, Offered, true)
		// First ACK arrives with 1ms jitter above the seeded handshake RTT.
		e.OnAck(Ack{
			Ctr: 1, Number: 1, Packets: 1, Bytes: 1200,
			RecvAt: 61 * time.Millisecond,
		}, t0.Add(61*time.Millisecond))

		if v := e.View(); v.ProbeRTT || v.Mode != "startup" {
			t.Fatalf("after first post-jump ACK: Mode=%q ProbeRTT=%v, want startup/false", v.Mode, v.ProbeRTT)
		}
		if e.rate.pacingGain != 1 || e.rate.cwndGain != 2 || e.rate.minAt != t0 {
			t.Fatalf("state after jump: pacing=%v cwnd=%v minAt=%v, want 1/2/%v",
				e.rate.pacingGain, e.rate.cwndGain, e.rate.minAt, t0)
		}
	})

	t.Run("seeded-jump-initializes-own-for-probebw", func(t *testing.T) {
		e := NewAt(t0)
		e.Seed(60 * time.Millisecond)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
		e.Offer(1<<20, t0)

		e.OnSend(1, 1200, t0, Offered, true)
		e.OnAck(Ack{
			Ctr: 1, Number: 1, Packets: 1, Bytes: 1200,
			RecvAt: 60 * time.Millisecond,
		}, t0.Add(60*time.Millisecond))

		t1 := t0.Add(60 * time.Millisecond)
		e.Offer(1<<20, t1)
		if e.rate.own != 60*time.Millisecond {
			t.Fatalf("own=%v after seeded jump + matching ACK, want 60ms", e.rate.own)
		}
		e.rate.enterProbeBW(t1)
		if e.rate.held(65 * time.Millisecond) {
			t.Fatalf("held(65ms)=true with minRTT=60ms own=%v, want false", e.rate.own)
		}
	})

	t.Run("seeded-jump-lower-rtt-updates-own", func(t *testing.T) {
		e := NewAt(t0)
		e.Seed(100 * time.Millisecond)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 80 * time.Millisecond})
		e.Offer(1<<20, t0)

		e.OnSend(1, 1200, t0, Offered, true)
		e.OnAck(Ack{
			Ctr: 1, Number: 1, Packets: 1, Bytes: 1200,
			RecvAt: 60 * time.Millisecond,
		}, t0.Add(60*time.Millisecond))

		if e.rate.minRTT != 60*time.Millisecond || e.rate.own != 60*time.Millisecond {
			t.Fatalf("minRTT=%v own=%v after lower RTT sample, want 60ms/60ms", e.rate.minRTT, e.rate.own)
		}
	})

	t.Run("stale-recon-minat-waits-for-hold", func(t *testing.T) {
		e := NewAt(t0)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
		// Small exchange during crRecon establishes minRTT and minAt=t0+60ms.
		e.Offer(1200, t0)
		e.OnSend(1, 1200, t0, Offered, true)
		e.OnAck(Ack{
			Ctr: 1, Number: 1, Packets: 1, Bytes: 1200,
			RecvAt: 60 * time.Millisecond,
		}, t0.Add(60*time.Millisecond))

		// Idle past minRTTWindow, then bulk transfer triggers Careful Resume jump.
		t1 := t0.Add(minRTTWindow + time.Second)
		e.Offer(1<<20, t1)
		if !e.rate.hold {
			t.Fatal("expected Careful Resume jump with hold=true")
		}
		e.OnSend(2, 1200, t1, Offered, true)
		e.OnAck(Ack{
			Ctr: 2, Number: 2, Packets: 2, Bytes: 2400,
			RecvAt: t1.Sub(t0) + 61*time.Millisecond,
		}, t1.Add(61*time.Millisecond))

		if v := e.View(); v.ProbeRTT || v.Mode != "startup" || e.rate.pacingGain != 1 || e.rate.cwndGain != 2 {
			t.Fatalf("ProbeRTT hijacked jump while hold=true: Mode=%q ProbeRTT=%v pacing=%v cwnd=%v",
				v.Mode, v.ProbeRTT, e.rate.pacingGain, e.rate.cwndGain)
		}

		// Once Careful Resume finishes (hold cleared), the stale minAt legitimately triggers ProbeRTT.
		t2 := t1.Add(70 * time.Millisecond)
		e.Offer(1<<20, t2)
		if e.rate.hold {
			t.Fatal("expected Careful Resume to finish validation and clear hold")
		}
		e.OnSend(3, 1200, t2, Offered, true)
		e.OnAck(Ack{
			Ctr: 3, Number: 3, Packets: 3, Bytes: 3600,
			RecvAt: t2.Sub(t0) + 65*time.Millisecond,
		}, t2.Add(65*time.Millisecond))
		if v := e.View(); !v.ProbeRTT {
			t.Fatalf("after hold cleared with stale minAt: Mode=%q ProbeRTT=%v, want probe-rtt/true", v.Mode, v.ProbeRTT)
		}
	})
}

func TestJumpClearsStaleFilled(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)

	setupLateJump := func(t *testing.T) (*Estimator, time.Time) {
		t.Helper()
		e := NewAt(t0)
		e.Seed(60 * time.Millisecond)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})

		// Six small packets drive the regular controller through Startup -> Drain -> ProbeBW
		// while Careful Resume stays in crRecon (waiting <= initCwnd).
		for i := uint64(1); i <= 6; i++ {
			at := t0.Add(time.Duration(i-1) * 100 * time.Millisecond)
			e.Offer(1200, at)
			e.OnSend(i, 1200, at, Offered, true)
			e.OnAck(Ack{
				Ctr: i, Number: i, Packets: i, Bytes: i * 1200,
				RecvAt: at.Sub(t0) + 30*time.Millisecond,
			}, at.Add(60*time.Millisecond))
			if i == 5 {
				if v := e.View(); v.Mode != "drain" || !v.Filled {
					t.Fatalf("after pkt 5: Mode=%q Filled=%v, want drain/true", v.Mode, v.Filled)
				}
			}
		}
		if v := e.View(); v.Mode != "probe-bw" || !v.Filled || v.Resume != "waiting" {
			t.Fatalf("before late jump: Mode=%q Filled=%v Resume=%q, want probe-bw/true/waiting",
				v.Mode, v.Filled, v.Resume)
		}

		tJump := t0.Add(600 * time.Millisecond)
		e.Offer(1<<20, tJump)
		if v := e.View(); v.Resume != "jumped" || v.Mode != "startup" || v.Filled ||
			!e.rate.hold || e.rate.pacingGain != 1 || e.rate.cwndGain != 2 {
			t.Fatalf("at late jump: Resume=%q Mode=%q Filled=%v hold=%v pacing=%v cwnd=%v, want jumped/startup/false/true/1/2",
				v.Resume, v.Mode, v.Filled, e.rate.hold, e.rate.pacingGain, e.rate.cwndGain)
		}
		return e, tJump
	}

	t.Run("normal-ack-and-validation-without-stale-filled", func(t *testing.T) {
		e, tJump := setupLateJump(t)

		e.OnSend(7, 1200, tJump, Offered, true)
		e.OnAck(Ack{
			Ctr: 7, Number: 7, Packets: 7, Bytes: 7 * 1200,
			RecvAt: 630 * time.Millisecond,
		}, tJump.Add(60*time.Millisecond))
		if v := e.View(); v.Mode != "startup" || v.ProbeRTT || v.Filled ||
			!e.rate.hold || e.rate.pacingGain != 1 || e.rate.cwndGain != 2 {
			t.Fatalf("after pkt 7 ACK during hold: Mode=%q ProbeRTT=%v Filled=%v hold=%v pacing=%v cwnd=%v",
				v.Mode, v.ProbeRTT, v.Filled, e.rate.hold, e.rate.pacingGain, e.rate.cwndGain)
		}

		tVal := tJump.Add(61 * time.Millisecond)
		e.Offer(1<<20, tVal)
		if v := e.View(); v.Resume != "validated" || v.Mode != "startup" || v.Filled ||
			e.rate.hold || e.rate.pacingGain != bbrHighGain || e.rate.cwndGain != bbrHighGain {
			t.Fatalf("after validation: Resume=%q Mode=%q Filled=%v hold=%v pacing=%v cwnd=%v",
				v.Resume, v.Mode, v.Filled, e.rate.hold, e.rate.pacingGain, e.rate.cwndGain)
		}

		// Subsequent genuine queue growth in resumed Startup still marks the pipe full.
		for i := uint64(8); i <= 10; i++ {
			at := tVal.Add(time.Duration(i-7) * 150 * time.Millisecond)
			e.Offer(1<<20, at)
			e.OnSend(i, 1200, at, Offered, true)
			e.OnAck(Ack{
				Ctr: i, Number: i, Packets: i, Bytes: i * 1200,
				RecvAt: at.Sub(t0) + 70*time.Millisecond,
			}, at.Add(100*time.Millisecond))
		}
		if v := e.View(); !v.Filled || v.Mode != "drain" {
			t.Fatalf("after post-validation queue growth: Mode=%q Filled=%v, want drain/true", v.Mode, v.Filled)
		}
	})

	t.Run("high-rtt-during-hold-no-drain-or-probe-rtt", func(t *testing.T) {
		e, tJump := setupLateJump(t)

		for i := uint64(7); i <= 9; i++ {
			at := tJump.Add(time.Duration(i-7) * time.Millisecond)
			e.OnSend(i, 1200, at, Offered, true)
		}
		e.Offer(1<<20, tJump.Add(61*time.Millisecond))

		// First two ACKs carry OWD=100ms, RTT=130ms (> minRTT+own+keep=120ms), 1ms apart.
		for i := uint64(7); i <= 8; i++ {
			off := time.Duration(i-7) * time.Millisecond
			e.OnAck(Ack{
				Ctr: i, Number: i, Packets: i, Bytes: i * 1200,
				RecvAt: 700*time.Millisecond + off,
			}, tJump.Add(130*time.Millisecond+off))
			if v := e.View(); v.Mode != "startup" || v.ProbeRTT || v.Filled ||
				!e.rate.hold || e.rate.pacingGain != 1 || e.rate.cwndGain != 2 {
				t.Fatalf("after pkt %d high-RTT ACK during hold: Mode=%q ProbeRTT=%v Filled=%v hold=%v pacing=%v cwnd=%v",
					i, v.Mode, v.ProbeRTT, v.Filled, e.rate.hold, e.rate.pacingGain, e.rate.cwndGain)
			}
		}

		// Once took > minRTT/4 with sustained queuing and low arrival rate, crReport still retreats and marks filled.
		e.OnAck(Ack{
			Ctr: 9, Number: 9, Packets: 9, Bytes: 9 * 1200,
			RecvAt: 730 * time.Millisecond,
		}, tJump.Add(160*time.Millisecond))
		if v := e.View(); v.Resume != "retreated" || !v.Filled || e.rate.hold || v.Mode != "drain" {
			t.Fatalf("after queued retreat report: Resume=%q Mode=%q Filled=%v hold=%v, want retreated/drain/true/false",
				v.Resume, v.Mode, v.Filled, e.rate.hold)
		}
	})
}

func TestJumpOverlongAndTimeout(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)

	t.Run("overlong-mtu-probe-during-jump-still-validates", func(t *testing.T) {
		e := NewAt(t0)
		e.Seed(60 * time.Millisecond)
		e.Longest(1300)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond, More: true})
		e.Offer(1<<20, t0)

		// Send four 1200 B packets and one 1400 B MTU probe (pkt 4) during crUnvalidated.
		for i := uint64(1); i <= 5; i++ {
			size := 1200
			if i == 4 {
				size = 1400
			}
			e.OnSend(i, size, t0.Add(time.Duration(i-1)*time.Millisecond), Offered, true)
		}

		// Enter crValidating once the unvalidated RTT has elapsed.
		tVal := t0.Add(61 * time.Millisecond)
		e.Offer(1<<20, tVal)
		if !e.rate.hold || e.rate.cr.state != crValidating {
			t.Fatalf("expected crValidating with hold=true, got state=%d hold=%v", e.rate.cr.state, e.rate.hold)
		}

		// Report acknowledges the 4 normal packets; pkt 4 (1400 B > Longest) was dropped and skipped by span().
		e.OnAck(Ack{
			Ctr: 5, Number: 5, Packets: 4, Bytes: 4 * 1200,
			RecvAt: 34 * time.Millisecond,
		}, t0.Add(64*time.Millisecond))

		if v := e.View(); v.Resume != "validated" || e.rate.hold || v.Mode != "startup" ||
			e.rate.pacingGain != bbrHighGain || e.rate.cwndGain != bbrHighGain {
			t.Fatalf("after span skips overlong probe: Resume=%q hold=%v Mode=%q pacing=%v cwnd=%v",
				v.Resume, e.rate.hold, v.Mode, e.rate.pacingGain, e.rate.cwndGain)
		}
	})

	t.Run("all-jump-packets-overlong-after-mtu-cut-clears-hold", func(t *testing.T) {
		e := NewAt(t0)
		e.Seed(60 * time.Millisecond)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
		e.Offer(1<<20, t0)

		// All unvalidated jump packets are 1400 B and dropped before MTU is learned.
		e.OnSend(1, 1400, t0, Offered, true)
		e.OnSend(2, 1400, t0.Add(time.Millisecond), Offered, true)

		tVal := t0.Add(65 * time.Millisecond)
		e.Offer(1<<20, tVal)
		e.Longest(1300)
		e.OnSend(3, 1200, tVal, Offered, true)
		e.OnAck(Ack{
			Ctr: 3, Number: 3, Packets: 1, Bytes: 1200,
			RecvAt: 95 * time.Millisecond,
		}, tVal.Add(60*time.Millisecond))

		if v := e.View(); v.Resume != "retreated" || e.rate.hold {
			t.Fatalf("when all jump packets skipped as tooLong: Resume=%q hold=%v, want retreated/false",
				v.Resume, e.rate.hold)
		}
	})

	t.Run("validating-timeout-rescues-uncounted-without-clipping-long-rtt", func(t *testing.T) {
		// Standard 60ms path where Rest() drops the send ring before pkt 2 is accounted for.
		e := NewAt(t0)
		e.Seed(60 * time.Millisecond)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
		e.Offer(1<<20, t0)
		e.OnSend(1, 1200, t0, Offered, true)
		e.OnSend(2, 1200, t0.Add(time.Millisecond), Offered, true)
		e.Offer(1<<20, t0.Add(61*time.Millisecond))
		e.OnAck(Ack{
			Ctr: 1, Number: 1, Packets: 1, Bytes: 1200,
			RecvAt: 30 * time.Millisecond,
		}, t0.Add(60*time.Millisecond))

		// Idle past restAfter clears e.sent/e.tags, so pkt 2 can never enter crFate.
		tMid := t0.Add(6 * time.Second)
		e.Rest(tMid)
		e.Offer(1<<20, tMid)
		if !e.rate.hold {
			t.Fatal("crValidating expired prematurely before minRTTWindow")
		}

		// Past minRTTWindow, validation settles on the accounted packet instead of stranding hold.
		e.Offer(1<<20, t0.Add(60*time.Millisecond+minRTTWindow+time.Second))
		if v := e.View(); v.Resume != "validated" || e.rate.hold {
			t.Fatalf("after crValidating timeout: Resume=%q hold=%v, want validated/false", v.Resume, e.rate.hold)
		}

		// Long-RTT (3s) path is not clipped at 10s (< 4*minRTT=12s) and expires only past 4*minRTT.
		longRTT := 3 * time.Second
		e2 := NewAt(t0)
		e2.Seed(longRTT)
		e2.Resume(Resume{Bandwidth: 10e6, MinRTT: longRTT})
		e2.Offer(1<<20, t0)
		e2.OnSend(1, 1200, t0, Offered, true)
		e2.Offer(1<<20, t0.Add(longRTT))
		e2.Offer(1<<20, t0.Add(longRTT+11*time.Second))
		if !e2.rate.hold {
			t.Fatal("long-RTT (3s) crValidating expired at 11s before 4*minRTT (12s)")
		}
		e2.Offer(1<<20, t0.Add(longRTT+13*time.Second))
		if v := e2.View(); v.Resume != "retreated" || e2.rate.hold {
			t.Fatalf("long-RTT after 4*minRTT: Resume=%q hold=%v, want retreated/false", v.Resume, e2.rate.hold)
		}
	})
}

func TestJumpEarlyOverlong(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	ms := time.Millisecond
	e := NewAt(t0)
	e.Seed(80 * ms)
	e.Resume(Resume{Bandwidth: 10e6, MinRTT: 80 * ms})
	e.Offer(1<<20, t0)
	e.OnSend(1, 1400, t0, Offered, true)
	e.Longest(1300)
	e.OnAck(Ack{Ctr: 1, Number: 1, Bytes: 1400, Packets: 1, RecvAt: 30 * ms}, t0.Add(60*ms))
	if !e.rate.hold || e.rate.cr.sent != 0 {
		t.Fatal("expected the early probe to be excluded before validation")
	}
	e.Offer(1<<20, t0.Add(80*ms))
	if e.rate.hold || e.View().Resume != "retreated" {
		t.Errorf("hold still true after the unvalidated round trip, state=%v sent=%v until=%v", e.rate.cr.state, e.rate.cr.sent, e.rate.cr.until.Sub(t0))
	}
}

func TestJumpDatagramTimeout(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	ms := time.Millisecond
	e := NewAt(t0)
	e.Seed(60 * ms)
	e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * ms})
	e.Held(t0)
	e.Offer(-1, t0)
	e.OnSend(1, 1200, t0, Offered, true)
	e.Offer(-1, t0.Add(80*ms))
	e.Rest(t0.Add(6 * time.Second))
	e.Offer(-1, t0.Add(12*time.Second))
	if e.rate.hold || e.View().Resume != "retreated" {
		t.Errorf("hold still true after validating deadline, state=%v sent=%v", e.rate.cr.state, e.rate.cr.sent)
	}
}

func TestJumpRestAfterQueueRetreat(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	e := NewAt(t0)
	e.Seed(60 * time.Millisecond)
	e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
	// Application limited during the jump, enough to take a rests snapshot.
	e.Offer(64<<10, t0)
	send := func(i uint64, ms time.Duration) { e.OnSend(i, 1200, t0.Add(ms*time.Millisecond), Offered, true) }
	ack := func(i uint64, ms time.Duration) {
		e.OnAck(Ack{Ctr: i, Number: i, Packets: i, Bytes: i * 1200, RecvAt: (ms - 30) * time.Millisecond}, t0.Add(ms*time.Millisecond))
	}
	send(1, 0)
	send(2, 1)
	send(3, 2)
	ack(1, 60)
	e.Offer(0, t0.Add(61*time.Millisecond))
	ack(2, 120)
	ack(3, 121)
	if v := e.View(); v.Mode != "probe-bw" || v.Resume != "retreated" {
		t.Fatalf("unexpected mode %s, resume %s", v.Mode, v.Resume)
	}
	before := e.View().Bandwidth
	e.Offer(1200, t0.Add(500*time.Millisecond))
	send(4, 500)
	ack(4, 560)
	if v := e.View(); v.Bandwidth >= crJumpShare*10e6 {
		t.Fatalf("idle round restored the rejected jump: before %v, after %v", before, v.Bandwidth)
	}
}

func TestJumpFirstEventAfterRest(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	for _, ackFirst := range []bool{false, true} {
		e := NewAt(t0)
		e.Seed(60 * time.Millisecond)
		e.Resume(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond})
		e.Offer(1<<20, t0)
		e.OnSend(1, 1200, t0, Offered, true)
		e.Rest(t0.Add(6 * time.Second))
		late := t0.Add(12 * time.Second)
		if ackFirst {
			e.OnAck(Ack{Ctr: 1, Number: 1, Packets: 1, Bytes: 1200, RecvAt: 30 * time.Millisecond}, late)
		} else {
			e.Offer(1<<20, late)
		}
		if v := e.View(); v.Resume != "retreated" || e.rate.hold {
			t.Fatalf("ackFirst=%v: %q hold=%v", ackFirst, v.Resume, e.rate.hold)
		}
	}
}
