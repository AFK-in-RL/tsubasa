// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package cc

import (
	"math"
	"testing"
	"time"
)

func runCRJudge(hint Resume, delivered, lost float64) *Rate {
	t0 := time.Unix(1_700_000_000, 0)
	r := NewRate(1200)
	r.seed = hint.MinRTT
	r.crStart(hint)
	r.crCheck(t0, 1<<20)
	r.cr.sent = delivered + lost
	r.crCheck(t0.Add(hint.MinRTT), 1<<20)
	r.crFate(delivered, lost)
	return r
}

func TestCRJudgeLossThreshold(t *testing.T) {
	t.Run("high-seen-cannot-disable-loss-retreat", func(t *testing.T) {
		cases := []struct {
			name            string
			seen            float64
			delivered, lost float64
		}{
			{"seen-0.80-loss-99pct", 0.80, 1_200, 118_800},
			{"seen-0.80-loss-91pct", 0.80, 10_800, 109_200},
			{"seen-0.67-loss-100pct", 0.67, 0, 120_000},
			{"seen-1.00-loss-99pct", 1.00, 1_200, 118_800},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := runCRJudge(Resume{
					Bandwidth: 10e6,
					MinRTT:    60 * time.Millisecond,
					Seen:      tc.seen,
				}, tc.delivered, tc.lost)
				if r.cr.outcome != "retreated" {
					t.Fatalf("outcome=%q, want retreated (seen=%v loss=%.3f)", r.cr.outcome, tc.seen, tc.lost/(tc.delivered+tc.lost))
				}
			})
		}
	})

	t.Run("self-measured-high-loss-still-validates", func(t *testing.T) {
		for _, loss := range []float64{0.70, 0.80, 0.90} {
			r := runCRJudge(Resume{
				Bandwidth: 10e6,
				MinRTT:    60 * time.Millisecond,
				Loss:      loss,
				Seen:      loss,
			}, (1-loss)*120_000, loss*120_000)
			if r.cr.outcome != "validated" {
				t.Fatalf("loss=%.2f: outcome=%q, want validated", loss, r.cr.outcome)
			}
			wantLF := 1 / (1 - loss)
			if math.Abs(r.lossFactor()-wantLF) > 1e-6 {
				t.Fatalf("loss=%.2f: lossFactor=%v, want %v", loss, r.lossFactor(), wantLF)
			}
		}
		// Exceeding the 95% ceiling still retreats even at 90% self-measured loss.
		r := runCRJudge(Resume{
			Bandwidth: 10e6,
			MinRTT:    60 * time.Millisecond,
			Loss:      0.90,
			Seen:      0.90,
		}, 4_800, 115_200)
		if r.cr.outcome != "retreated" {
			t.Fatalf("loss=0.90 with 96%% actual loss: outcome=%q, want retreated", r.cr.outcome)
		}
	})

	t.Run("low-and-mid-loss-margins-unchanged", func(t *testing.T) {
		if r := runCRJudge(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond}, 96_000, 4_000); r.cr.outcome != "validated" {
			t.Fatalf("0%% usual, 4%% loss: outcome=%q, want validated", r.cr.outcome)
		}
		if r := runCRJudge(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond}, 94_000, 6_000); r.cr.outcome != "retreated" {
			t.Fatalf("0%% usual, 6%% loss: outcome=%q, want retreated", r.cr.outcome)
		}
		if r := runCRJudge(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond, Loss: 0.20}, 71_000, 29_000); r.cr.outcome != "validated" {
			t.Fatalf("20%% usual, 29%% loss: outcome=%q, want validated", r.cr.outcome)
		}
		if r := runCRJudge(Resume{Bandwidth: 10e6, MinRTT: 60 * time.Millisecond, Loss: 0.20}, 69_000, 31_000); r.cr.outcome != "retreated" {
			t.Fatalf("20%% usual, 31%% loss: outcome=%q, want retreated", r.cr.outcome)
		}
	})
}
