// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package cc

import (
	"math"
	"testing"
	"time"
)

func TestRateWindowClampsWithoutOverflow(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	const maxPart = math.MaxInt / 8

	check := func(t *testing.T, label string, r *Rate) {
		t.Helper()
		bdp := r.bdp()
		unheard := r.unheard()
		out := r.out()
		cwnd := r.cwnd()
		if bdp < 0 || bdp > maxPart {
			t.Errorf("%s: bdp=%d out of [0, %d]", label, bdp, maxPart)
		}
		if unheard < 0 || unheard > maxPart {
			t.Errorf("%s: unheard=%d out of [0, %d]", label, unheard, maxPart)
		}
		if out < minCwndPackets*r.mss || out > maxPart {
			t.Errorf("%s: out=%d out of [%d, %d]", label, out, minCwndPackets*r.mss, maxPart)
		}
		if cwnd < out || cwnd > 2*maxPart || 2*cwnd <= 0 || 2*cwnd < cwnd {
			t.Errorf("%s: cwnd=%d overflows or wraps (2*cwnd=%d)", label, cwnd, 2*cwnd)
		}
	}

	cases := []struct {
		name string
		bw   float64
		rtt  time.Duration
		back time.Duration
	}{
		// Overflows 32-bit int even at a 10 Gbit/s rate over a 1 s RTT.
		{"10gbps-1s-rtt", 10e9 / 8, time.Second, time.Second},
		// Overflows 64-bit int directly in float64 -> int conversion.
		{"extreme-bw", 1e19, time.Second, time.Second},
		{"pos-inf", math.Inf(1), time.Second, time.Second},
		{"neg-inf", math.Inf(-1), time.Second, time.Second},
		{"nan-bw", math.NaN(), time.Second, time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRate(1200)
			if math.IsNaN(tc.bw) || tc.bw < 0 {
				r.bw.max = tc.bw
			} else {
				r.bw.update(0, tc.bw, 0)
			}
			r.minRTT, r.minAt = tc.rtt, t0
			r.trip = 2 * tc.rtt
			r.back = tc.back
			r.least.add(tc.rtt, t0)
			r.pathSampled = true
			r.lossDown, r.fateRuns = 0.8, 1

			// Startup (including trip > minRTT addition).
			r.mode, r.cwndGain = bbrStartup, bbrHighGain
			check(t, "startup", r)

			// ProbeBW with own < minRTT branch.
			r.mode, r.cwndGain = bbrProbeBW, 2
			r.own = tc.rtt / 2
			check(t, "probe-bw", r)

			// ProbeRTT branch.
			r.ask(0.5)
			check(t, "probe-rtt", r)
		})
	}

	t.Run("normal-values-preserved", func(t *testing.T) {
		r := NewRate(1200)
		r.bw.update(0, 10e6, 0) // 10 MB/s
		r.minRTT, r.minAt = 50*time.Millisecond, t0
		r.back = 10 * time.Millisecond
		r.pathSampled = true
		r.mode, r.cwndGain = bbrProbeBW, 2

		if got, want := r.bdp(), 500_000; got != want {
			t.Fatalf("bdp=%d, want %d", got, want)
		}
		if got, want := r.unheard(), 100_000; got != want {
			t.Fatalf("unheard=%d, want %d", got, want)
		}
		if got, want := r.out(), 1_000_000+3*1200; got != want {
			t.Fatalf("out=%d, want %d", got, want)
		}
		if got, want := r.cwnd(), 1_100_000+3*1200; got != want {
			t.Fatalf("cwnd=%d, want %d", got, want)
		}
	})

	t.Run("exact-truncation-order", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			bw       float64
			rtt, own time.Duration
			loss     float64
			want     int
		}{
			// Short-own ProbeBW branch: product 63749.99999999999 truncates before + 3*mss.
			{"10Mbit/s-35ms-16ms", 10e6 / 8, 35 * time.Millisecond, 16 * time.Millisecond, 0, 67349},
			// Standard ProbeBW branch: product 29999.999999999996 truncates before + 3*mss.
			{"1Mbit/s-78ms-loss35", 1e6 / 8, 78 * time.Millisecond, 78 * time.Millisecond, 0.35, 33599},
		} {
			r := NewRate(1200)
			r.bw.update(0, tc.bw, 0)
			r.minRTT, r.minAt, r.own = tc.rtt, t0, tc.own
			if tc.loss > 0 {
				r.lossDown, r.fateRuns = tc.loss, 1
			}
			r.pathSampled = true
			r.mode, r.cwndGain = bbrProbeBW, 2
			if got := r.out(); got != tc.want {
				t.Errorf("%s out=%d, want %d", tc.name, got, tc.want)
			}
			if got := r.cwnd(); got != tc.want {
				t.Errorf("%s cwnd=%d, want %d", tc.name, got, tc.want)
			}
		}
	})

	t.Run("32bit-active-saturation-boundary", func(t *testing.T) {
		r := NewRate(1200)
		r.bw.update(0, 10e9/8, 0)
		r.minRTT, r.minAt = 120*time.Millisecond, t0
		r.own = 120 * time.Millisecond
		r.pathSampled = true
		r.mode, r.cwndGain = bbrProbeBW, 2

		want := 300_003_600
		if math.MaxInt == math.MaxInt32 {
			if maxPart != 268_435_455 {
				t.Fatalf("32-bit maxPart=%d, want 268435455", maxPart)
			}
			want = maxPart
		}
		if got := r.out(); got != want {
			t.Fatalf("10Gbit/s 120ms out=%d, want %d", got, want)
		}
		if got := r.cwnd(); got != want {
			t.Fatalf("10Gbit/s 120ms cwnd=%d, want %d", got, want)
		}
	})
}
