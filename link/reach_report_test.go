// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"fmt"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/cc"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func newReachPair(t *testing.T, maxWire int, fec bool) (s, r *Link) {
	t.Helper()
	psk := crypto.DerivePSK("link-reach-zero-evidence-test-psk-001")
	caps := (crypto.Capabilities &^ crypto.CapPQ) | crypto.CapAlong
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
	rwire, srvSess, err := resp.Accept(hello)
	if err != nil {
		t.Fatal(err)
	}
	cliSess, err := init.Finish(rwire)
	if err != nil {
		t.Fatal(err)
	}
	if s, err = New(cliSess, sizing.Window{}, maxWire, sizing.Auto); err != nil {
		t.Fatal(err)
	}
	if r, err = New(srvSess, sizing.Window{}, maxWire, sizing.Auto); err != nil {
		t.Fatal(err)
	}
	if fec {
		s.EnableFEC(16, 1)
		r.EnableFEC(16, 1)
	}
	s.timed.Store(true)
	return s, r
}

func reachSnap(l *Link) (int, reach) {
	l.pmu.RLock()
	defer l.pmu.RUnlock()
	return l.baseMaxWire, l.paths[0].reach
}

func probeStep(t *testing.T, s *Link, now time.Time, delta uint64, came [2]uint64, sm cc.Sample) (int, reach) {
	t.Helper()
	if out := s.lengths(now); len(out) != reachTries+2 {
		t.Fatalf("lengths() = %d probes, want %d", len(out), reachTries+2)
	}
	_, rc := reachSnap(s)
	s.reached(0, rc.asked+delta, came, sm, now.Add(10*time.Millisecond))
	return reachSnap(s)
}

func TestReachReportVisibility(t *testing.T) {
	const mtu, under = 1400, 1400/2 + reachRoom
	t0 := time.Unix(1_700_000_000, 0)
	allOnes := [2]uint64{^uint64(0), ^uint64(0)}
	low119 := [2]uint64{^uint64(0), (uint64(1) << 55) - 1} // probe 0 slid out; probes 1..9 missed
	noBit127 := [2]uint64{^uint64(0), ^uint64(1 << 63)}    // bit 127 clear (+127: probe 9 missed; +126: probe 9 hit, probe 8 missed)
	dt := 10 * time.Millisecond

	start := func(fec bool) *Link {
		s, _ := newReachPair(t, mtu, fec)
		s.reached(0, 1, allOnes, cc.Sample{Suspect: mtu - 32}, t0)
		return s
	}

	// Table: single-round visibility & observed-miss decisions.
	for _, tc := range []struct {
		name     string
		fec      bool
		delta    uint64
		came     [2]uint64
		sample   cc.Sample
		wantBase int
		wantOver int
	}{
		{"slide_out_128", true, 128, allOnes, cc.Sample{}, under, mtu},
		{"partial_127", true, 127, allOnes, cc.Sample{}, under, mtu},
		{"partial_127_miss", true, 127, noBit127, cc.Sample{}, reachLeast, under},
		{"single_empty_came", false, 1, [2]uint64{}, cc.Sample{}, under, mtu},
		{"stale_drops_above_sent", true, 128, allOnes, cc.Sample{Drops: mtu - 32}, under, mtu},
		{"strong_drops_on_blind_waits", true, 128, allOnes, cc.Sample{Drops: 600}, reachLeast, under},
		{"asked_plus_119_nine_missed", true, 119, low119, cc.Sample{}, reachLeast, under},
		{"full_coverage_blackout", true, 1, [2]uint64{1, 0}, cc.Sample{}, reachLeast, under},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := start(tc.fec)
			base, rc := probeStep(t, s, t0, tc.delta, tc.came, tc.sample)
			if base != tc.wantBase || rc.over != tc.wantOver || rc.waits || rc.next != t0.Add(dt) {
				t.Fatalf("base=%d over=%d waits=%v next=%v, want %d/%d/false/immediate", base, rc.over, rc.waits, rc.next, tc.wantBase, tc.wantOver)
			}
			if tc.wantBase == under {
				if base, rc = probeStep(t, s, t0.Add(dt), 0, allOnes, cc.Sample{}); base != mtu || rc.waits {
					t.Fatalf("clean recovery: base=%d waits=%v, want %d/false", base, rc.waits, mtu)
				}
			}
		})
	}

	// Multi-round counterexamples: mixed slide-out+empty, repeated empty at n==asked, repeated partial asked+126.
	for _, tc := range []struct {
		name   string
		d1, d2 uint64
		c1, c2 [2]uint64
	}{
		{"slide_out_then_empty_came", 128, 1, allOnes, [2]uint64{}},
		{"repeated_empty_exact_asked", 0, 0, [2]uint64{}, [2]uint64{}},
		{"repeated_asked_plus_126_partial", 126, 126, noBit127, noBit127},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := start(false)
			probeStep(t, s, t0, tc.d1, tc.c1, cc.Sample{})
			base, rc := probeStep(t, s, t0.Add(dt), tc.d2, tc.c2, cc.Sample{})
			t2 := t0.Add(2 * dt)
			if base != under || rc.next.Sub(t2) < reachRest {
				t.Fatalf("round 2: base=%d backoff=%v, want %d/>=%v", base, rc.next.Sub(t2), under, reachRest)
			}
			// Weak Suspect during backoff is suppressed; full report after backoff clears blind and recovers.
			s.reached(0, rc.asked+129, allOnes, cc.Sample{Suspect: 600}, t2.Add(dt))
			if out := s.lengths(t2.Add(dt)); len(out) != 0 {
				t.Fatalf("Suspect bypassed backoff with %d probes", len(out))
			}
			needVerify := rc.over < mtu
			t3 := t2.Add(reachRest)
			base, rc = probeStep(t, s, t3, 0, allOnes, cc.Sample{})
			if needVerify {
				if rc.next != t3.Add(dt) {
					t.Fatalf("full report did not clear backoff: next=%v, want %v", rc.next, t3.Add(dt))
				}
				base, rc = probeStep(t, s, t3.Add(dt), 0, allOnes, cc.Sample{})
			}
			if base != mtu || rc.waits {
				t.Fatalf("recovery: base=%d waits=%v, want %d/false", base, rc.waits, mtu)
			}
		})
	}

	t.Run("drops_breaks_backoff_and_late_report_recovers", func(t *testing.T) {
		s := start(true)
		probeStep(t, s, t0, 128, allOnes, cc.Sample{})
		_, rc := probeStep(t, s, t0.Add(dt), 128, allOnes, cc.Sample{})
		t3 := t0.Add(3 * dt)
		s.reached(0, rc.asked+130, allOnes, cc.Sample{Drops: 600}, t3)
		if base, rc := reachSnap(s); base != reachLeast || rc.next != t3 {
			t.Fatalf("Drops during backoff: base=%d next=%v, want %d/immediate", base, rc.next, reachLeast)
		}
		// No reports at all emits 0 extra probes; late full report still recovers.
		s2 := start(true)
		_ = s2.lengths(t0)
		if out := s2.lengths(t0.Add(time.Second)); len(out) != 0 {
			t.Fatalf("emitted %d probes with no reports", len(out))
		}
		_, rc2 := reachSnap(s2)
		s2.reached(0, rc2.asked, allOnes, cc.Sample{}, t0.Add(2*time.Second))
		if base, rc2 := reachSnap(s2); base != mtu || rc2.waits {
			t.Fatalf("late recovery: base=%d waits=%v, want %d/false", base, rc2.waits, mtu)
		}
	})
}

func TestGatherCodedReportPiggyback(t *testing.T) {
	const mtu = 1400
	s, r := newReachPair(t, mtu, true)
	s.reached(0, 1, [2]uint64{^uint64(0), ^uint64(0)}, cc.Sample{Suspect: mtu - 32}, time.Now())
	for _, w := range s.lengths(time.Now()) {
		if _, _, _, err := r.DecodeOn(nil, w, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	r.rmu.Lock()
	r.paths[1].pkts, r.paths[1].highAt = 1, time.Now()
	r.rmu.Unlock()
	r.ctl.owed.Or(1 << 1)

	// 45 B room fits AckLen (39 B) but not AckLen+CameLen (55 B): skips coded path 0, sends path 1 only.
	fields := r.gather(0, time.Now(), 45, false)
	tag, val, rest, ok := frame.NextField(fields)
	ack, okAck := frame.ParseAck(val)
	if !ok || !okAck || tag != frame.FieldReport || len(rest) != 0 || ack.Path != 1 || r.ctl.owed.Load() != 1 {
		t.Fatalf("tight gather: ok=%v/%v tag=%d rest=%d path=%d owed=%#x", ok, okAck, tag, len(rest), ack.Path, r.ctl.owed.Load())
	}
	// Real sealAs tight piggyback leaves path 0 owed so TellOn restores 1400 B.
	r.pmu.RLock()
	plLen := r.baseMaxWire - r.around() - 47
	r.pmu.RUnlock()
	rev := make([]byte, plLen)
	rev[0] = byte(frame.TypeKeepalive)
	piggy, _ := r.sealAs(nil, 0, rev, 0, true, false, time.Now())
	if _, _, _, err := s.DecodeOn(nil, piggy, time.Now()); err != nil {
		t.Fatal(err)
	}
	if base, _ := reachSnap(s); base == reachLeast {
		t.Fatalf("0%%-loss tight piggyback collapsed base=%d", base)
	}
	if _, _, _, err := s.DecodeOn(nil, r.TellOn(0), time.Now()); err != nil {
		t.Fatal(err)
	}
	if base, rc := reachSnap(s); base != mtu || rc.waits {
		t.Fatalf("after coded report: base=%d waits=%v, want %d/false", base, rc.waits, mtu)
	}
	// Standalone empty packet whose total room is permanently 45 B falls back to short AckLen.
	r.rmu.Lock()
	r.paths[0].coded = true
	r.rmu.Unlock()
	r.pmu.Lock()
	r.baseMaxWire = r.around() + 3 + 45
	r.pmu.Unlock()
	r.ctl.owed.Or(1)
	if w := r.TellOn(0); w == nil || r.ctl.owed.Load() != 0 {
		t.Fatalf("tiny standalone report stalled: wireNil=%v owed=%#x", w == nil, r.ctl.owed.Load())
	}
}

func TestReachConvergesOnRealMTUDrop(t *testing.T) {
	for _, fec := range []bool{true, false} {
		mode := "stream"
		if fec {
			mode = "along"
		}
		for _, targetMTU := range []int{1150, 1000, 508} {
			t.Run(fmt.Sprintf("%s_%d", mode, targetMTU), func(t *testing.T) {
				const initMTU = 1400
				s, r := newReachPair(t, initMTU, fec)
				now := time.Now()
				s.reached(0, 1, [2]uint64{^uint64(0), ^uint64(0)}, cc.Sample{Suspect: initMTU - 32}, now)
				settled := false
				for round := range 8 {
					probes := s.lengths(now)
					if len(probes) == 0 {
						t.Fatalf("round %d: sent 0 probes before settling", round)
					}
					delivered := 0
					for _, w := range probes {
						if len(w) <= targetMTU {
							if _, _, _, err := r.DecodeOn(nil, w, time.Now()); err != nil {
								t.Fatal(err)
							}
							delivered++
						}
					}
					if delivered == 0 || r.ctl.owed.Load() == 0 {
						var small []byte
						if fec {
							p := frame.AppendDataShort(make([]byte, frame.SourceHdr, frame.SourceHdr+frame.DataShort+64), make([]byte, 64), uint32(round))
							frame.PutSource(p, uint32(s.along.sent.Add(p[frame.SourceHdr:], time.Now())))
							small, _ = s.sealAs(nil, 0, p, frame.FlagWant, true, false, time.Now())
						} else if w, err := s.AppendStream(nil, 0, 1, make([]byte, 64), false, time.Now()); err != nil {
							t.Fatal(err)
						} else {
							small = w
						}
						if _, _, _, err := r.DecodeOn(nil, small, time.Now()); err != nil {
							t.Fatal(err)
						}
						r.ctl.owed.Or(1)
					}
					now = time.Now()
					if _, _, _, err := s.DecodeOn(nil, r.TellOn(0), now); err != nil {
						t.Fatal(err)
					}
					if _, rc := reachSnap(s); !rc.waits && rc.next.After(now) && rc.rest >= reachAgain {
						settled = true
						break
					}
				}
				if base, _ := reachSnap(s); !settled || base > targetMTU || base < max(targetMTU-reachNear, reachLeast) {
					t.Fatalf("settled=%v base=%d, want in [%d, %d]", settled, base, max(targetMTU-reachNear, reachLeast), targetMTU)
				}
			})
		}
	}
}
