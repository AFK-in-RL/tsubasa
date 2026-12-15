// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"testing"
	"time"
)

// However low the rate estimate, pacing lets the smallest window through each
// round trip: the samples that correct the estimate keep coming.
func TestPacingNeverStarvesBelowTheSmallestWindow(t *testing.T) {
	b := newBBR(1200)
	b.bw.update(1, 15) // an estimate gone wrong: 15 bytes a second
	b.minRTT = 10 * time.Millisecond
	floor := float64(minCwndPackets*1200) / 0.010
	for _, g := range []float64{bbrHighGain, 1 / bbrHighGain, 1, 0.75, 1.25} {
		b.pacingGain = g
		if r := b.pacingRate(10 * time.Millisecond); r < floor {
			t.Fatalf("gain %.2f: pacing %.0f B/s, under the smallest window per round trip %.0f", g, r, floor)
		}
	}
	b.bw.update(2, 50e6)
	b.pacingGain = 1
	if r := b.pacingRate(10 * time.Millisecond); r != 50e6 {
		t.Fatalf("pacing %.0f B/s at an estimate of 50e6 and gain 1", r)
	}
}

// fold runs n cycles of fates through the controller, packet by packet: per
// cycle a megabyte sent while draining and one while cruising, lost at the
// given rates, interleaved as on a path.
func fold(b *bbr, n int, downLoss, cruiseLoss float64) {
	const pkt = 1200
	var dAcc, cAcc float64
	for i := 0; i < n; i++ {
		for j := 0; j < (1<<20)/pkt; j++ {
			dAcc += downLoss
			b.fateOf(0, pkt, dAcc >= 1)
			if dAcc >= 1 {
				dAcc--
			}
			cAcc += cruiseLoss
			b.fateOf(1, pkt, cAcc >= 1)
			if cAcc >= 1 {
				cAcc--
			}
			b.fateOf(2, pkt, true) // probing above the rate: overflow there is expected, and not counted
		}
	}
}

// Loss that is the same whether the sender drains or cruises is the path's:
// the rate makes up for it. Loss that rises when cruising is not: nothing is
// made up for.
func TestRandomLossIsMadeUpForAndCongestionIsNot(t *testing.T) {
	b := newBBR(1200)
	if f := b.lossFactor(); f != 1 {
		t.Fatalf("factor %.3f before anything was measured", f)
	}
	fold(b, 6, 0.10, 0.10)
	if f := b.lossFactor(); f < 1/(1-0.10)-0.01 || f > 1/(1-0.10)+0.01 {
		t.Fatalf("10%% random loss: factor %.3f, want %.3f", f, 1/(1-0.10))
	}
	c := newBBR(1200)
	fold(c, 6, 0.02, 0.15)
	if f := c.lossFactor(); f != 1 {
		t.Fatalf("loss rising with the rate (2%% draining, 15%% cruising): factor %.3f, want 1", f)
	}
	d := newBBR(1200)
	fold(d, 6, 0.60, 0.60)
	if f := d.lossFactor(); f > 1/(1-maxRandomLoss)+1e-9 {
		t.Fatalf("60%% loss: factor %.3f, beyond the cap %.3f", f, 1/(1-maxRandomLoss))
	}
	b.bw.update(1, 1e6)
	b.minRTT = 100 * time.Millisecond
	b.pacingGain = 1
	if r := b.pacingRate(100 * time.Millisecond); r < 1e6/(1-0.10)*0.99 {
		t.Fatalf("pacing %.0f under 10%% random loss at an estimate of 1e6", r)
	}
}

// Startup slows to a quarter of its growth on a round that shows a queue,
// resumes full growth if the queue subsides, ends after three such rounds in
// a row, and never on loss alone.
func TestStartupEndsOnAQueueNotOnLoss(t *testing.T) {
	b := newBBR(1200)
	b.minRTT = 100 * time.Millisecond
	round := func(rtt time.Duration) { b.roundMinRTT = rtt; b.checkStartupQueue() }
	for i := 0; i < 6; i++ {
		round(101 * time.Millisecond) // no queue, whatever is lost
	}
	if b.filled || b.pacingGain != bbrHighGain {
		t.Fatalf("startup changed with no queue in sight (gain %.2f)", b.pacingGain)
	}
	round(140 * time.Millisecond)
	if b.filled || b.pacingGain != cssGain {
		t.Fatalf("after a round with a queue: filled %v gain %.2f, want gain %.2f", b.filled, b.pacingGain, cssGain)
	}
	round(101 * time.Millisecond)
	if b.pacingGain != bbrHighGain {
		t.Fatalf("a queue that subsided left the gain at %.2f", b.pacingGain)
	}
	round(140 * time.Millisecond)
	round(140 * time.Millisecond)
	if b.filled {
		t.Fatal("startup ended after two rounds with a queue")
	}
	round(140 * time.Millisecond)
	if !b.filled {
		t.Fatal("startup went on after three rounds with a queue")
	}
}

func TestProbeRTTKeepsHalfThePath(t *testing.T) {
	b := newBBR(1200)
	b.bw.update(1, 5e6)
	b.minRTT = 200 * time.Millisecond
	b.mode = bbrProbeRTT
	if w, want := b.cwnd(), int(0.5*5e6*0.2); w != want {
		t.Fatalf("ProbeRTT window %d, want half the path, %d", w, want)
	}
}

// ProbeRTT must be entered once minRTT expires (even when the triggering ACK
// carries an RTT sample), arm its timer once inflight drains to the half-BDP
// ProbeRTT target, and exit after both probeRTTTime and one packet-timed round
// without immediately re-entering after a long idle pause.
func TestProbeRTTEntryDrainAndExit(t *testing.T) {
	const (
		mss    = 1200
		bw     = 10e6 // 10 MB/s -> BDP = 1 MB at 100ms, ProbeRTT target = 500 KB
		rtt    = 100 * time.Millisecond
		target = 500_000
	)
	newSteady := func(t0 time.Time, filled bool) *bbr {
		b := newBBR(mss)
		b.filled = filled
		if filled {
			b.enterProbeBW(t0)
		}
		b.bw.update(1, bw)
		b.pathSampled = true
		b.minRTT, b.minAt = rtt, t0
		b.nextRoundAt = 10_000
		return b
	}

	t0 := time.Unix(1_700_000_000, 0)

	// 1. Entry with RTT sample, drain to half-BDP target, round completes before
	//    200ms timer, exits cleanly back to ProbeBW on timer expiry.
	b := newSteady(t0, true)
	t1 := t0.Add(minRTTWindow + time.Second)
	b.onAck(t1, 20_000, rateSample{rate: bw, priorDelivered: 10_000, rtt: rtt + 20*time.Millisecond}, target+100_000)
	if b.mode != bbrProbeRTT {
		t.Fatalf("after minRTT expiry with RTT sample: mode=%v, want bbrProbeRTT", b.mode)
	}
	if !b.probeRTTUntil.IsZero() {
		t.Fatalf("armed ProbeRTT timer while inflight exceeded target")
	}
	// Still above target -> must not arm timer.
	b.onAck(t1.Add(10*time.Millisecond), 21_200, rateSample{priorDelivered: 20_000, rtt: rtt}, target+1)
	if !b.probeRTTUntil.IsZero() {
		t.Fatalf("armed ProbeRTT timer while inflight=%d > target=%d", target+1, target)
	}
	// Drain to exactly half-BDP target -> arms 200ms timer, does NOT self-complete.
	tDrain := t1.Add(50 * time.Millisecond)
	const dDrain = uint64(30_000)
	b.onAck(tDrain, dDrain, rateSample{priorDelivered: dDrain, rtt: rtt}, target)
	if b.probeRTTUntil.IsZero() || b.probeRTTRound {
		t.Fatalf("on drain to target: until=%v round=%v, want armed & false", b.probeRTTUntil, b.probeRTTRound)
	}
	if b.mode != bbrProbeRTT {
		t.Fatalf("exited ProbeRTT on the same ACK that armed it")
	}
	// Round completes at +100ms (< 200ms): must latch probeRTTRound and stay in ProbeRTT.
	b.onAck(tDrain.Add(100*time.Millisecond), dDrain+mss, rateSample{priorDelivered: dDrain, rtt: rtt}, target)
	if !b.probeRTTRound || b.mode != bbrProbeRTT {
		t.Fatalf("after round before 200ms: round=%v mode=%v", b.probeRTTRound, b.mode)
	}
	// Timer expires at +200ms: must exit cleanly to ProbeBW.
	b.onAck(tDrain.Add(probeRTTTime), dDrain+2*mss, rateSample{priorDelivered: dDrain + mss, rtt: rtt}, target)
	if b.mode != bbrProbeBW {
		t.Fatalf("after 200ms + round: mode=%v, want bbrProbeBW", b.mode)
	}

	// 2. Entry with rs.rtt == 0, timer expires before round completes, exits on round completion,
	//    then enters and exits a second ProbeRTT cycle cleanly.
	b2 := newSteady(t0, true)
	b2.onAck(t1, 20_000, rateSample{priorDelivered: 10_000}, target)
	if b2.mode != bbrProbeRTT {
		t.Fatalf("entry without RTT sample: mode=%v, want bbrProbeRTT", b2.mode)
	}
	b2.onAck(t1.Add(10*time.Millisecond), 30_000, rateSample{priorDelivered: 20_000, rtt: rtt}, target)
	// +210ms but priorDelivered < 30_000 -> round not done yet, stay in ProbeRTT.
	b2.onAck(t1.Add(220*time.Millisecond), 31_200, rateSample{priorDelivered: 25_000, rtt: rtt}, target)
	if b2.mode != bbrProbeRTT {
		t.Fatalf("exited ProbeRTT before round completed")
	}
	// Now priorDelivered == 30_000 -> round completes and timer already elapsed -> exit!
	tExit := t1.Add(230 * time.Millisecond)
	b2.onAck(tExit, 32_400, rateSample{priorDelivered: 30_000, rtt: rtt}, target)
	if b2.mode != bbrProbeBW {
		t.Fatalf("did not exit ProbeRTT once round completed after timer: mode=%v", b2.mode)
	}
	// Second cycle after another minRTTWindow.
	t2 := tExit.Add(minRTTWindow + time.Second)
	b2.onAck(t2, 40_000, rateSample{priorDelivered: 32_400, rtt: rtt}, target)
	if b2.mode != bbrProbeRTT {
		t.Fatalf("second cycle did not enter ProbeRTT")
	}
	b2.onAck(t2.Add(10*time.Millisecond), 50_000, rateSample{priorDelivered: 40_000, rtt: rtt}, target)
	b2.onAck(t2.Add(250*time.Millisecond), 51_200, rateSample{priorDelivered: 50_000, rtt: rtt}, target)
	if b2.mode != bbrProbeBW {
		t.Fatalf("second cycle did not exit ProbeRTT: mode=%v", b2.mode)
	}

	// 3. Long idle pause (> minRTTWindow) while ProbeRTT timer is armed must exit
	//    and NOT immediately re-enter ProbeRTT on the same ACK, even when the
	//    exiting ACK has rs.rtt == 0 (leaving expired == true), and minAt must be
	//    refreshed so the next ACK stays in ProbeBW.
	b3 := newSteady(t0, true)
	b3.onAck(t1, 20_000, rateSample{priorDelivered: 10_000}, target)
	b3.onAck(t1.Add(10*time.Millisecond), 30_000, rateSample{priorDelivered: 20_000}, target)
	tAfterIdle := t1.Add(minRTTWindow + 5*time.Second)
	b3.onAck(tAfterIdle, 31_200, rateSample{priorDelivered: 30_000}, target)
	if b3.mode != bbrProbeBW {
		t.Fatalf("after long idle in ProbeRTT (rs.rtt==0): mode=%v, want bbrProbeBW (must not immediately re-enter)", b3.mode)
	}
	b3.onAck(tAfterIdle.Add(10*time.Millisecond), 32_400, rateSample{priorDelivered: 31_200}, target)
	if b3.mode != bbrProbeBW {
		t.Fatalf("next ACK after ProbeRTT exit re-entered ProbeRTT: mode=%v (minAt not refreshed)", b3.mode)
	}

	// 4. Unfilled (Startup) connection returns to bbrStartup after ProbeRTT,
	//    and small-BDP window uses minCwndPackets*mss floor.
	b4 := newSteady(t0, false)
	b4.bw.update(2, 10_000) // BDP = 1000B < 4*mss
	b4.onAck(t1, 20_000, rateSample{priorDelivered: 10_000, rtt: rtt}, minCwndPackets*mss)
	if b4.mode != bbrProbeRTT {
		t.Fatalf("unfilled entry: mode=%v, want bbrProbeRTT", b4.mode)
	}
	b4.onAck(t1.Add(10*time.Millisecond), 30_000, rateSample{priorDelivered: 20_000, rtt: rtt}, minCwndPackets*mss)
	b4.onAck(t1.Add(250*time.Millisecond), 31_200, rateSample{priorDelivered: 30_000, rtt: rtt}, minCwndPackets*mss)
	if b4.mode != bbrStartup {
		t.Fatalf("unfilled exit: mode=%v, want bbrStartup", b4.mode)
	}
}

// The repairs a round of tail packets gets: enough that the round seldom
// fails as a whole, by the binomial chances of packets and repairs lost.
func TestRepairsForAWholeRound(t *testing.T) {
	for _, c := range []struct {
		p    float64
		k    int
		want [2]int // at least, at most
	}{
		{0.03, 52, [2]int{4, 6}},
		{0.075, 52, [2]int{8, 12}},
		{0.2, 32, [2]int{12, 20}},
		{0.01, 1, [2]int{1, 1}},
	} {
		r := repairsFor(c.p, c.k)
		if r < c.want[0] || r > c.want[1] {
			t.Errorf("p %.3f k %d: %d pairs, want %d..%d (fails %.3f)", c.p, c.k, r, c.want[0], c.want[1], roundFails(c.p, c.k, r))
		}
		if r < c.k && roundFails(c.p, c.k, r) > tailFail {
			t.Errorf("p %.3f k %d: %d pairs fail %.3f of the time", c.p, c.k, r, roundFails(c.p, c.k, r))
		}
		if r > 1 && roundFails(c.p, c.k, r-1) <= tailFail {
			t.Errorf("p %.3f k %d: %d pairs, one fewer would do", c.p, c.k, r)
		}
	}
}

// repairsFor against its definition, one count of repairs tried after
// another with roundFails, for every size of round and losses from the least
// that are protected to more than half; and more packets never need fewer
// repairs, which the budget's search for the round it can afford relies on.
func TestRepairsForIsTheFewestThatDo(t *testing.T) {
	slow := func(p float64, k int) int {
		for r := 1; r < k; r++ {
			if roundFails(p, k, r) <= tailFail {
				return r
			}
		}
		return k
	}
	for _, p := range []float64{tailMinLoss, 0.005, 0.01, 0.02, 0.03, 0.05, 0.075, 0.1, 0.133, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.5, 0.566, 0.61, 0.75, 0.9} {
		prev := 0
		for k := 1; k <= tailMax; k++ {
			got, want := repairsFor(p, k), slow(p, k)
			if got != want {
				t.Fatalf("p %.3f k %d: %d pairs, the definition gives %d", p, k, got, want)
			}
			if got < prev {
				t.Fatalf("p %.3f: %d packets need %d pairs, %d packets %d", p, k-1, prev, k, got)
			}
			prev = got
			if r := max(got/2, 1); k > 1 {
				a, b := roundFailsOf(binomRow(k, p), p, r), roundFails(p, k, r)
				if d := a - b; d > 1e-9 || d < -1e-9 {
					t.Fatalf("p %.3f k %d r %d: the round fails with chance %v, the definition gives %v", p, k, r, a, b)
				}
			}
		}
	}
	if repairsFor(0, 20) != 1 || repairsFor(1, 20) != 20 || repairsFor(0.2, 1) != 1 || repairsFor(0.2, 0) != 0 {
		t.Fatal("the edges: no loss, all lost, one packet, none")
	}
}

// A first sample from a packet or two with nothing behind them -- 414 bytes
// a second, as a lone datagram's ACK gave -- is application-limited and
// leaves the window where it started; one that measured the path, however
// small, sets it, down to the smallest window.
func TestAnApplicationLimitedEstimateDoesNotShrinkTheWindow(t *testing.T) {
	b := newBBR(1300)
	b.onAck(time.Now(), 1300, rateSample{rate: 414, appLimited: true, rtt: 46 * time.Millisecond}, 0)
	if w := b.cwnd(); w < b.initCwnd {
		t.Fatalf("window %d after an application-limited 414 B/s sample, under the initial %d", w, b.initCwnd)
	}
	c := newBBR(1300)
	c.onAck(time.Now(), 1300, rateSample{rate: 414, rtt: 46 * time.Millisecond}, 0)
	if w := c.cwnd(); w >= c.initCwnd {
		t.Fatalf("window %d after a 414 B/s sample that measured the path: it should follow the estimate down", w)
	}
}
