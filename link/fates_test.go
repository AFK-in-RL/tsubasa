// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"math"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/fec"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func TestTallyWeatherAllLost(t *testing.T) {
	var exact tally
	exact.add(8, 8)

	var faded tally
	faded.add(4, 0)
	faded.add(4, 2)
	faded.fade(math.Exp(-45))
	faded.add(8, 8)
	if faded.off <= 0 || faded.lost != faded.n {
		t.Fatalf("faded = %+v, want off > 0 and lost == n", faded)
	}

	for _, tc := range []struct {
		name string
		t    tally
	}{
		{"exact", exact},
		{"faded", faded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tc.t.weather()
			if w.loss != 1 || w.clump != 1 || w.lone() != 1 {
				t.Fatalf("weather() = %+v (lone=%v), want loss=1 clump=1", w, w.lone())
			}
			if got := fec.Enough(0.6, w.clump, 1, alongSoonMiss); got <= 0 {
				t.Fatalf("fec.Enough(0.6, %v, 1, %v) = %v, want > 0", w.clump, alongSoonMiss, got)
			}
		})
	}
}

func TestFatesFilterAllLostFinite(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	var f fates
	f.went(0, 500, t0)
	f.went(1, 500, t0.Add(time.Millisecond))   // lost normal packet
	f.went(2, 0, t0.Add(2*time.Millisecond))   // arrived filler (excluded)
	f.went(3, 500, t0.Add(3*time.Millisecond)) // arrived normal packet (held back)
	f.told(3, [2]uint64{0b11, 0}, 0, t0.Add(4*time.Millisecond))
	w, m := f.weather()
	if m != 1 || w.loss != 1 || w.clump != 1 || w.lone() != 1 {
		t.Fatalf("weather() = (%+v, m=%v) lone=%v, want ({loss:1 clump:1}, m=1)", w, m, w.lone())
	}
	if got := fec.Enough(0.6, w.clump, 1, alongSoonMiss); got <= 0 {
		t.Fatalf("fec.Enough(0.6, %v, 1, %v) = %v, want > 0", w.clump, alongSoonMiss, got)
	}
}

func TestFatesSkipEarlyUnknownPackets(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	var f fates
	// PN 0 arrived and PN 1 was an early lost probe before Along enabled fates; PN 2 is the first went.
	f.went(2, 500, t0)
	f.told(2, [2]uint64{0b101, 0}, 0, t0.Add(time.Millisecond))
	if f.judged != 2 || f.all.lost != 0 || f.all.n != 1 {
		t.Fatalf("after first report: judged=%d all=%+v, want judged=2 n=1 lost=0", f.judged, f.all)
	}
	// Subsequent normal loss on PN 3 still counts.
	for i := uint64(3); i <= 8; i++ {
		f.went(i, 500, t0.Add(time.Duration(i)*time.Millisecond))
	}
	f.told(8, [2]uint64{0b1011111, 0}, 0, t0.Add(10*time.Millisecond))
	if f.judged < 3 || f.all.lost != 1 {
		t.Fatalf("after PN 3 drop: judged=%d all=%+v, want judged>=3 lost=1", f.judged, f.all)
	}
}

func TestFatesTightenOrdering(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wentFirst bool
	}{
		{"went_then_setMost", true},
		{"setMost_then_went", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Unix(1_700_000_000, 0)
			var f fates
			f.setMost(1400)
			for i := uint64(0); i <= 100; i++ {
				f.went(i, 500, t0.Add(time.Duration(i)*time.Millisecond))
			}
			at0 := t0.Add(105 * time.Millisecond)
			f.told(100, [2]uint64{^uint64(0), ^uint64(0)}, 0, at0)
			before := f.all
			if before.n == 0 || before.lost != 0 {
				t.Fatalf("precondition: before=%+v, want n>0 lost=0", before)
			}

			// Interleave oversized PN 101 (1300 B) and shrink to 1150 B in either order.
			if tc.wentFirst {
				f.went(101, 1300, t0.Add(101*time.Millisecond))
				f.setMost(1150)
			} else {
				f.setMost(1150)
				f.went(101, 1300, t0.Add(101*time.Millisecond))
			}
			// PN 102 (500 B) is lost; PN 103..115 arrive.
			for i := uint64(102); i <= 115; i++ {
				f.went(i, 500, t0.Add(time.Duration(i)*time.Millisecond))
			}
			came := [2]uint64{^uint64(0) &^ (1<<(115-101) | 1<<(115-102)), ^uint64(0)}
			at1 := t0.Add(205 * time.Millisecond)
			f.told(115, came, 0, at1)

			if f.judged < 102 {
				t.Fatalf("judged = %d, want >= 102", f.judged)
			}
			wantN := before.n*math.Exp(-float64(at1.Sub(at0))/float64(fatesKeep)) + float64(f.judged-101)
			if f.all.lost != 1 || math.Abs(f.all.n-wantN) > 1e-6 {
				t.Fatalf("all = %+v (judged=%d), want n=%v lost=1", f.all, f.judged, wantN)
			}
		})
	}
}

func newFatesTestPair(t *testing.T, maxWire int) *Link {
	t.Helper()
	psk := crypto.DerivePSK("fates-filter-test-key-0123456789abcdef01")
	caps := (crypto.Capabilities &^ crypto.CapPQ) | crypto.CapAlong | crypto.CapProbed
	init, err := crypto.NewInitiator(psk)
	if err != nil {
		t.Fatal(err)
	}
	init.Announce(caps)
	resp := crypto.NewResponder(psk)
	resp.Announce(caps)
	hello, err := init.Hello()
	if err != nil {
		t.Fatal(err)
	}
	rwire, _, err := resp.Accept(hello)
	if err != nil {
		t.Fatal(err)
	}
	cliSess, err := init.Finish(rwire)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := New(cliSess, sizing.Window{}, maxWire, sizing.Auto)
	if err != nil {
		t.Fatal(err)
	}
	sender.EnableFEC(16, 1)
	sender.WantReports(alongReports)
	sender.along.wants.Store(true)
	return sender
}

type sentRec struct {
	ctr, num uint64
	bytes    int
	lost     bool
}

func ackFor(path uint8, recs []sentRec, now, epoch time.Time) frame.Ack {
	last := recs[len(recs)-1]
	var came [2]uint64
	var pkts, total uint64
	for _, r := range recs {
		if r.lost {
			continue
		}
		pkts++
		total += uint64(r.bytes)
		if d := last.num - r.num; d < 128 {
			came[d/64] |= 1 << (d % 64)
		}
	}
	return frame.Ack{Path: path, Ctr: last.ctr, Packets: pkts, Bytes: total, RecvAt: uint64(now.Sub(epoch).Microseconds()), Came: came}
}

func emitBatch(l *Link, path uint8, t0 time.Time, step *int, n, wireLen int, filler, lost bool) []sentRec {
	out := make([]sentRec, 0, n)
	plLen := max(wireLen-l.sess.Overhead(), frame.DataShort+1)
	for range n {
		var pl []byte
		if filler {
			pl = frame.BuildProbe(reachRun, uint16(wireLen), plLen)
		} else {
			pl = frame.AppendDataShort(nil, make([]byte, plLen-frame.DataShort), uint32(*step))
		}
		w, ctr := l.sealAs(nil, path, pl, 0, true, filler, t0.Add(time.Duration(*step)*time.Millisecond))
		out = append(out, sentRec{ctr: ctr, num: crypto.ParseCounter(ctr).Number, bytes: len(w), lost: lost})
		*step++
	}
	return out
}

func TestFatesExcludesFittingFiller(t *testing.T) {
	s := newFatesTestPair(t, 1400)
	t0, step := s.epoch.Add(10*time.Millisecond), 0
	var recs []sentRec
	recs = append(recs, emitBatch(s, 0, t0, &step, 40, 500, false, false)...)
	// Drop 6 fitting-size (500 B) and 4 oversized (1500 B) reach probe fillers.
	fillers := emitBatch(s, 0, t0, &step, 6, 500, true, true)
	fillers = append(fillers, emitBatch(s, 0, t0, &step, 4, 1500, true, true)...)
	recs = append(recs, fillers...)
	recs = append(recs, emitBatch(s, 0, t0, &step, 15, 500, false, false)...)

	at1 := t0.Add(time.Duration(step+5) * time.Millisecond)
	s.reported(ackFor(0, recs, at1, s.epoch), at1, false)

	p0 := s.paths[0]
	p0.fates.mu.Lock()
	all, judged := p0.fates.all, p0.fates.judged
	p0.fates.mu.Unlock()
	if lastFiller := fillers[len(fillers)-1].num; judged < lastFiller {
		t.Fatalf("judged=%d < lastFiller=%d", judged, lastFiller)
	}
	if all.lost != 0 || all.n != float64(judged-10) {
		t.Fatalf("all = %+v, want n=%v lost=0 (judged=%d)", all, float64(judged-10), judged)
	}

	// Drain held-back normal tail with fillers, then verify a purely filler window (all == 0)
	// advances judged without modifying all.
	recs = append(recs, emitBatch(s, 0, t0, &step, 8, 500, true, false)...)
	at2 := t0.Add(time.Duration(step+5) * time.Millisecond)
	s.reported(ackFor(0, recs, at2, s.epoch), at2, false)
	p0.fates.mu.Lock()
	allBefore, judgedBefore := p0.fates.all, p0.fates.judged
	p0.fates.mu.Unlock()

	recs = append(recs, emitBatch(s, 0, t0, &step, 8, 500, true, false)...)
	at3 := t0.Add(time.Duration(step+5) * time.Millisecond)
	s.reported(ackFor(0, recs, at3, s.epoch), at3, false)
	p0.fates.mu.Lock()
	allAfter, judgedAfter := p0.fates.all, p0.fates.judged
	p0.fates.mu.Unlock()
	if judgedAfter <= judgedBefore || allAfter != allBefore {
		t.Fatalf("filler-only report: judged %d->%d all %+v->%+v", judgedBefore, judgedAfter, allBefore, allAfter)
	}
}

func TestFatesLinkMTUAndObfs(t *testing.T) {
	fatesState := func(l *Link, path uint8) (all tally, judged uint64, most int) {
		f := &l.paths[path].fates
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.all, f.judged, f.most
	}

	t.Run("fits_shrink_preserves_prior_and_filters_stragglers", func(t *testing.T) {
		s := newFatesTestPair(t, 1400)
		t0, step := s.epoch.Add(10*time.Millisecond), 0
		var recs []sentRec
		recs = append(recs, emitBatch(s, 0, t0, &step, 40, 500, false, false)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 3, 500, false, true)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 15, 500, false, false)...)
		at1 := t0.Add(time.Duration(step+5) * time.Millisecond)
		s.reported(ackFor(0, recs, at1, s.epoch), at1, false)
		before, _, _ := fatesState(s, 0)
		if before.lost != 3 {
			t.Fatalf("precondition: before.lost = %v, want 3", before.lost)
		}

		// Pre-shrink oversized drops are left unjudged by setMost without wiping before.
		recs = append(recs, emitBatch(s, 0, t0, &step, 8, 1300, false, true)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 10, 500, false, false)...)
		s.Fits(1150)
		at2 := t0.Add(time.Duration(step+5) * time.Millisecond)
		s.reported(ackFor(0, recs, at2, s.epoch), at2, false)
		afterShrink, judgedAtShrink, most := fatesState(s, 0)
		if most != 1150 || afterShrink != before {
			t.Fatalf("post-shrink: most=%d all=%+v, want 1150 and %+v", most, afterShrink, before)
		}

		// Post-shrink oversized stragglers are skipped via bitmap; small drops count with real decay.
		recs = append(recs, emitBatch(s, 0, t0, &step, 4, 1300, false, true)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 2, 500, false, true)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 20, 500, false, false)...)
		at3 := t0.Add(time.Duration(step+5) * time.Millisecond)
		s.reported(ackFor(0, recs, at3, s.epoch), at3, false)
		final, judgedFinal, _ := fatesState(s, 0)
		newJudged := judgedFinal - judgedAtShrink
		keep := math.Exp(-float64(at3.Sub(at1)) / float64(fatesKeep))
		wantLost, wantN := before.lost*keep+2, before.n*keep+float64(newJudged-4)
		if newJudged < 10 || math.Abs(final.lost-wantLost) > 1e-6 || math.Abs(final.n-wantN) > 1e-6 {
			t.Fatalf("final = %+v (newJudged=%d), want n=%v lost=%v", final, newJudged, wantN, wantLost)
		}
	})

	t.Run("obfs_init_and_runtime_switch", func(t *testing.T) {
		// Fits -> EnableObfs init order sets sealed limit = 1150 - 40 = 1110.
		s := newFatesTestPair(t, 1400)
		s.Fits(1150)
		s.EnableObfs(40)
		t0, step := s.epoch.Add(10*time.Millisecond), 0
		var recs []sentRec
		recs = append(recs, emitBatch(s, 0, t0, &step, 40, 1050, false, false)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 8, 1120, false, true)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 2, 1050, false, true)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 20, 1050, false, false)...)
		at := t0.Add(time.Duration(step+5) * time.Millisecond)
		s.reported(ackFor(0, recs, at, s.epoch), at, false)
		all, judged, most := fatesState(s, 0)
		if most != 1110 || judged < 50 || all.lost != 2 || all.n != float64(judged-8) {
			t.Fatalf("fits->obfs: most=%d judged=%d all=%+v, want most=1110 n=%v lost=2", most, judged, all, float64(judged-8))
		}

		// Runtime EnableObfs 5 -> 0 (widens 1145 -> 1150) then 0 -> 5 (shrinks 1150 -> 1145).
		s2 := newFatesTestPair(t, 1400)
		s2.EnableObfs(5)
		s2.Fits(1150)
		t0, step = s2.epoch.Add(10*time.Millisecond), 0
		recs = nil
		recs = append(recs, emitBatch(s2, 0, t0, &step, 40, 500, false, false)...)
		recs = append(recs, emitBatch(s2, 0, t0, &step, 4, 1147, false, true)...) // > 1145: skipped
		s2.EnableObfs(0)
		recs = append(recs, emitBatch(s2, 0, t0, &step, 3, 1147, false, true)...) // <= 1150: counted
		recs = append(recs, emitBatch(s2, 0, t0, &step, 20, 500, false, false)...)
		at1 := t0.Add(time.Duration(step+5) * time.Millisecond)
		s2.reported(ackFor(0, recs, at1, s2.epoch), at1, false)
		before, judged1, most := fatesState(s2, 0)
		if most != 1150 || judged1 < 47 || before.lost != 3 || before.n != float64(judged1-4) {
			t.Fatalf("5->0: most=%d judged=%d all=%+v, want most=1150 n=%v lost=3", most, judged1, before, float64(judged1-4))
		}

		recs = append(recs, emitBatch(s2, 0, t0, &step, 2, 1147, false, true)...) // in-flight before shrink
		s2.EnableObfs(5)
		allSw, judgedSw, most := fatesState(s2, 0)
		if most != 1145 || allSw != before {
			t.Fatalf("0->5 switch: most=%d all=%+v, want 1145 and %+v", most, allSw, before)
		}
		recs = append(recs, emitBatch(s2, 0, t0, &step, 4, 1147, false, true)...) // > 1145: skipped
		recs = append(recs, emitBatch(s2, 0, t0, &step, 2, 1140, false, true)...) // <= 1145: counted
		recs = append(recs, emitBatch(s2, 0, t0, &step, 20, 500, false, false)...)
		at2 := t0.Add(time.Duration(step+5) * time.Millisecond)
		s2.reported(ackFor(0, recs, at2, s2.epoch), at2, false)
		final, judged2, _ := fatesState(s2, 0)
		newJudged := judged2 - judgedSw
		keep := math.Exp(-float64(at2.Sub(at1)) / float64(fatesKeep))
		wantLost, wantN := before.lost*keep+2, before.n*keep+float64(newJudged-4)
		if newJudged < 10 || math.Abs(final.lost-wantLost) > 1e-6 || math.Abs(final.n-wantN) > 1e-6 {
			t.Fatalf("0->5 final = %+v (newJudged=%d), want n=%v lost=%v", final, newJudged, wantN, wantLost)
		}
	})

	t.Run("reported_updates_reach_before_fates", func(t *testing.T) {
		s := newFatesTestPair(t, 1400)
		t0, step := s.epoch.Add(10*time.Millisecond), 0
		var recs []sentRec
		recs = append(recs, emitBatch(s, 0, t0, &step, 40, 500, false, false)...)
		recs = append(recs, emitBatch(s, 0, t0, &step, 6, 1300, false, true)...)
		p0 := s.paths[0]
		probeLo := emitBatch(s, 0, t0, &step, 1, 1000, true, false)[0]
		probeHi := emitBatch(s, 0, t0, &step, 1, 1300, true, true)[0]
		probeEnd := emitBatch(s, 0, t0, &step, 1, 1000, true, false)[0]
		recs = append(recs, probeLo, probeHi, probeEnd)
		recs = append(recs, emitBatch(s, 0, t0, &step, 15, 500, false, false)...)
		s.pmu.Lock()
		p0.reach = reach{
			under: 1000, over: 1400, waits: true, asked: probeEnd.num,
			tried: []tried{{n: probeLo.num, long: 1000}, {n: probeHi.num, long: 1300}, {n: probeEnd.num, long: 1000}},
		}
		s.asking.Store(true)
		s.pmu.Unlock()

		at := t0.Add(time.Duration(step+5) * time.Millisecond)
		s.reported(ackFor(0, recs, at, s.epoch), at, false)
		all, _, most := fatesState(s, 0)
		if most != 1000 || all.lost != 0 {
			t.Fatalf("after probe report: most=%d all=%+v, want most=1000 lost=0", most, all)
		}
	})

	t.Run("inherit_and_two_path_isolation", func(t *testing.T) {
		old := newFatesTestPair(t, 1472)
		wantAll, wantAfter := tally{n: 200, lost: 10, off: 2}, tally{n: 40, lost: 2, off: 0.5}
		old.paths[0].fates.mu.Lock()
		old.paths[0].fates.all, old.paths[0].fates.after, old.paths[0].fates.clean = wantAll, wantAfter, 12
		old.paths[0].fates.mu.Unlock()
		old.pmu.Lock()
		old.paths[0].reach.most = 1150
		old.sizeLocked()
		old.pmu.Unlock()

		cur := newFatesTestPair(t, 1472)
		cur.InheritFEC(old)
		cur.InheritReach(old)
		cur.paths[0].fates.mu.Lock()
		gotAll, gotAfter, gotClean, gotMost := cur.paths[0].fates.all, cur.paths[0].fates.after, cur.paths[0].fates.clean, cur.paths[0].fates.most
		cur.paths[0].fates.mu.Unlock()
		if gotAll != wantAll || gotAfter != wantAfter || gotClean != 12 || gotMost != 1150 {
			t.Fatalf("inherit: all=%+v after=%+v clean=%v most=%d", gotAll, gotAfter, gotClean, gotMost)
		}

		s := newFatesTestPair(t, 1400)
		s.OpenPaths(2)
		active := []uint8{0, 1}
		s.ps.active.Store(&active)

		s.pmu.Lock()
		s.paths[0].reach.most = 1000
		s.sizeLocked()
		s.pmu.Unlock()
		_, _, m0 := fatesState(s, 0)
		_, _, m1 := fatesState(s, 1)
		if m0 != 1000 || m1 != 0 {
			t.Fatalf("isolated path most = (%d, %d), want (1000, 0)", m0, m1)
		}

		s.pmu.Lock()
		s.paths[1].reach.most = 1300
		s.sizeLocked()
		s.pmu.Unlock()
		s.Fits(1200)
		_, _, m0 = fatesState(s, 0)
		_, _, m1 = fatesState(s, 1)
		if m0 != 1000 || m1 != 1200 {
			t.Fatalf("post-Fits(1200) most = (%d, %d), want (1000, 1200)", m0, m1)
		}

		t0, step := s.epoch.Add(10*time.Millisecond), 0
		var recs []sentRec
		recs = append(recs, emitBatch(s, 1, t0, &step, 40, 500, false, false)...)
		recs = append(recs, emitBatch(s, 1, t0, &step, 4, 1250, false, true)...)
		recs = append(recs, emitBatch(s, 1, t0, &step, 2, 1100, false, true)...)
		recs = append(recs, emitBatch(s, 1, t0, &step, 15, 500, false, false)...)
		at := t0.Add(time.Duration(step+5) * time.Millisecond)
		s.reported(ackFor(1, recs, at, s.epoch), at, false)
		all1, judged1, _ := fatesState(s, 1)
		if judged1 < 46 || all1.lost != 2 || all1.n != float64(judged1-4) {
			t.Fatalf("path 1: judged=%d all=%+v, want n=%v lost=2", judged1, all1, float64(judged1-4))
		}
	})
}
