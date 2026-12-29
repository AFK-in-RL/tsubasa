// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package cc

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

func TestWeighLossCongestedThreshold(t *testing.T) {
	const mss = 1200
	bytes := float64(64 * mss)

	for _, tc := range []struct {
		down, up float64
		wantCong bool
	}{
		// Exact 0.02 low-loss floor and upstream parity through 0.50.
		{0.00, 0.019, false},
		{0.00, 0.021, true},
		{0.02, 0.039, false},
		{0.02, 0.041, true},
		{0.20, 0.29, false},
		{0.20, 0.31, true},
		{0.50, 0.74, false},
		{0.50, 0.76, true},
		// Above 0.50, survival halving keeps the threshold below 1 even past 2/3.
		{0.60, 0.79, false},
		{0.60, 0.81, true},
		{0.70, 0.84, false},
		{0.70, 0.86, true},
		{0.85, 0.93, true},
		{0.95, 0.98, true},
	} {
		r := NewRate(mss)
		r.fateRuns = 1
		r.lossDown = tc.down
		r.fate[0] = phaseFate{delivered: bytes * (1 - tc.down), lost: bytes * tc.down}
		r.fate[1] = phaseFate{delivered: bytes * (1 - tc.up), lost: bytes * tc.up}
		r.weighLoss()
		if r.congested != tc.wantCong {
			t.Errorf("down=%.2f up=%.3f: congested=%v, want %v (lf=%.2f)",
				tc.down, tc.up, r.congested, tc.wantCong, r.lossFactor())
		}
		if tc.wantCong && r.lossFactor() != 1 {
			t.Errorf("down=%.2f up=%.3f: congested lossFactor=%.2f, want 1",
				tc.down, tc.up, r.lossFactor())
		}
		if !tc.wantCong {
			wantLF := 1 / (1 - tc.down)
			if math.Abs(r.lossFactor()-wantLF) > 1e-9 {
				t.Errorf("down=%.2f up=%.3f: lossFactor=%.4f, want %.4f",
					tc.down, tc.up, r.lossFactor(), wantLF)
			}
		}
	}
}

func TestWeighLossScaleSustainedDrop(t *testing.T) {
	const mss = 1200
	setup := func(last, prev float64, fed bool) *Rate {
		r := NewRate(mss)
		r.bw.update(0, 25e6) // 200 Mbps
		r.lastRound, r.prevRound = last, prev
		r.fed = fed
		r.fateRuns = 1
		r.lossDown = 0
		r.fate[0] = phaseFate{delivered: 3e5, lost: 7e5} // 70% below-rate loss -> lf=10/3
		r.fate[1] = phaseFate{delivered: 8e6, lost: 2e6} // 20% cruise loss -> congested=false
		r.weighLoss()
		return r
	}

	// Sustained collapse (1.25 MB/s < 25/2, fed=true): scales stale peak by was/now = 0.30 -> 7.5 MB/s.
	r := setup(1.25e6, 1.25e6, true)
	if math.Abs(r.bw.get()-7.5e6) > 1e3 {
		t.Fatalf("collapse bw=%.0f B/s, want 7500000", r.bw.get())
	}

	// Delivery-floor case (10 MB/s < 25/2, fed=true, 10/25 = 0.40 > 0.30): stops at recent delivery.
	r = setup(10e6, 10e6, true)
	if math.Abs(r.bw.get()-10e6) > 1e3 {
		t.Fatalf("floor-bound bw=%.0f B/s, want 10000000", r.bw.get())
	}

	// Single-round Drain dip (last=6 MB/s, prev=20 MB/s >= 25/2, fed=true): must not scale peak down.
	r = setup(6e6, 20e6, true)
	if math.Abs(r.bw.get()-25e6) > 1e3 {
		t.Fatalf("single-round dip scaled bw=%.0f B/s, want 25000000", r.bw.get())
	}

	// App-limited round (identical 1.25 MB/s low-rate input, fed=false): lossDown/lossFactor
	// still update normally, while the bandwidth peak must not shrink.
	r = setup(1.25e6, 1.25e6, false)
	if math.Abs(r.lossDown-0.7) > 1e-9 || r.congested || math.Abs(r.lossFactor()-10.0/3.0) > 1e-9 {
		t.Fatalf("app-limited loss update: down=%.4f congested=%v lf=%.4f, want 0.7 false %.4f",
			r.lossDown, r.congested, r.lossFactor(), 10.0/3.0)
	}
	if math.Abs(r.bw.get()-25e6) > 1e3 {
		t.Fatalf("app-limited round scaled bw=%.0f B/s, want 25000000", r.bw.get())
	}
}

func TestCapacityCollapseDampsAmplification(t *testing.T) {
	// Deterministic 200 -> 10 Mbps FIFO drop at t=3s (10s total, 80 ms RTT, 120 ms queue).
	// Asserts both bounded post-drop overhead/lossFactor and sustained tail delivery.
	const mss = 1200
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e := NewAt(t0)
	e.Sizes(mss)
	e.rate.rng = rand.New(rand.NewPCG(1042, 1))

	rateBps := 200e6 / 8
	const (
		oneWay = 40 * time.Millisecond
		qMax   = 120 * time.Millisecond
		dropAt = 3 * time.Second
		dur    = 10 * time.Second
		tailAt = 8 * time.Second
	)
	type pkt struct {
		ctr, num uint64
		sz       int
		arr      time.Duration
	}
	type ackEv struct {
		a  Ack
		at time.Duration
	}
	var inFlight []pkt
	var acks []ackEv
	var ctr, num, rPkts, rBytes uint64
	var qTail, nextSend, lastAck time.Duration
	var pendingAck int
	var lastArr pkt
	var hasArr, dropped bool
	var mWire, mDeliv, tailDeliv, peakLF float64

	for nowD := time.Duration(0); nowD <= dur; nowD += 50 * time.Microsecond {
		now := t0.Add(nowD)
		if !dropped && nowD >= dropAt {
			dropped, rateBps = true, 10e6/8
			if qTail > nowD+qMax {
				qTail = nowD + qMax
			}
		}
		for len(inFlight) > 0 && inFlight[0].arr <= nowD {
			p := inFlight[0]
			inFlight = inFlight[1:]
			rPkts++
			rBytes += uint64(p.sz)
			if nowD >= dropAt {
				mDeliv += float64(p.sz)
			}
			if nowD >= tailAt {
				tailDeliv += float64(p.sz)
			}
			pendingAck, lastArr, hasArr = pendingAck+1, p, true
			if pendingAck >= 8 {
				acks = append(acks, ackEv{Ack{Ctr: p.ctr, Number: p.num, Packets: rPkts, Bytes: rBytes, RecvAt: p.arr}, p.arr + oneWay})
				lastAck, pendingAck = nowD, 0
			}
		}
		if pendingAck > 0 && hasArr && nowD-lastAck >= 2*time.Millisecond {
			acks = append(acks, ackEv{Ack{Ctr: lastArr.ctr, Number: lastArr.num, Packets: rPkts, Bytes: rBytes, RecvAt: lastArr.arr}, nowD + oneWay})
			lastAck, pendingAck = nowD, 0
		}
		for len(acks) > 0 && acks[0].at <= nowD {
			e.OnAck(acks[0].a, now)
			acks = acks[1:]
			if nowD >= dropAt {
				peakLF = max(peakLF, e.View().LossFactor)
			}
		}
		e.Offer(1<<20, now)
		for range 64 {
			v := e.View()
			if v.InFlight+mss > v.Window || nowD < nextSend {
				break
			}
			ctr++
			num++
			e.OnSend(ctr, mss, now, Offered, true)
			if nowD >= dropAt {
				mWire += mss
			}
			pace := v.Pacing
			if pace <= 0 {
				pace = 1e6
			}
			if nextSend < nowD-2*time.Millisecond {
				nextSend = nowD
			}
			nextSend += time.Duration(float64(mss) / pace * float64(time.Second))
			if qTail < nowD {
				qTail = nowD
			}
			ser := time.Duration(float64(mss) / rateBps * float64(time.Second))
			if qTail-nowD+ser > qMax {
				continue
			}
			qTail += ser
			inFlight = append(inFlight, pkt{ctr: ctr, num: num, sz: mss, arr: qTail + oneWay})
		}
	}

	wireOH := mWire / max(mDeliv, 1)
	tailMbps := tailDeliv * 8 / (dur - tailAt).Seconds() / 1e6
	t.Logf("200->10 collapse: wireOH=%.2fx peakLF=%.2fx tailDL=%.2f Mbps", wireOH, peakLF, tailMbps)
	if tailMbps < 8.0 {
		t.Fatalf("tail delivery %.2f Mbps < 8.0 Mbps (sender stalled)", tailMbps)
	}
	if wireOH > 7.0 || peakLF > 5.0 {
		t.Fatalf("collapse amplification storm: wireOH=%.2fx peakLF=%.2fx (want <=7.0x and <=5.0x)", wireOH, peakLF)
	}
}
