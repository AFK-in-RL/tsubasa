// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"math"
	"testing"
)

// Compare decisions, not the two differently rounded probabilities. Include
// the half-probability ties that changed decisions without the fallback.
func TestWholeRepairGrants(t *testing.T) {
	var c Conn
	var ref odds
	for _, tc := range []struct{ srcs, need, fly int }{
		{256, 0, 255}, {10, 23, 55}, {2, 0, 1}, {3, 0, 2}, {16, -2, 7}, {128, 0, 32}, {64, 3, 120},
	} {
		k := tc.srcs + max(tc.need, 0)
		s := stripe{
			on: &lane{}, uncut: true, ahead: true, k: k, fly: tc.srcs,
			repGot: max(-tc.need, 0), size: small + 1, members: make([]*sentPacket, k),
		}
		for _, p := range []float64{0.1, 0.4, 0.49999999999999983, 0.5, 0.5000000000000001, 0.5000000000000002, maxLoss} {
			s.on.loss.share = p
			prob := ref.coveredCut(p, 1, tc.need, tc.srcs, tc.fly)
			for _, aim := range []float64{bulk, sure, certain, prob, math.Nextafter(prob, 1)} {
				if aim <= 0 || aim > 1 {
					continue
				}
				s.aim = aim
				if got := c.stripeGrants(&s, 0, tc.fly); got != (prob < aim) {
					t.Fatalf("%+v p=%g aim=%.17g: got %t, reference %.17g", tc, p, aim, got, prob)
				}
			}
		}
	}
}

func BenchmarkWholeRepairGrants(b *testing.B) {
	for _, tc := range []struct {
		name      string
		loss      float64
		srcs, fly int
		whole     bool
	}{
		{"short", 0.1, 8, 1, true},
		{"medium", 0.4, 128, 85, true},
		{"long", 0.8, 256, 510, true},
		{"tie", 0.5, 256, 255, true},
		{"halves", 0.4, 128, 170, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var c Conn
			s := stripe{
				on: &lane{}, uncut: tc.whole, ahead: true, k: tc.srcs, fly: tc.srcs,
				size: small + 1, aim: bulk, members: make([]*sentPacket, tc.srcs),
			}
			s.on.loss.share = tc.loss
			b.ReportAllocs()
			for b.Loop() {
				c.stripeGrants(&s, 0, tc.fly)
			}
		})
	}
}
