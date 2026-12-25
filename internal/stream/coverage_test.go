// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import "testing"

func BenchmarkRepairCoverage(b *testing.B) {
	for _, tc := range []struct {
		name             string
		loss             float64
		need, srcs, reps int
	}{
		{"short", 0.1, 3, 0, 4},
		{"medium", 0.4, 77, 0, 128},
		{"long", 0.8, 102, 0, 512},
		{"in-flight", 0.4, 0, 192, 128},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var o odds
			b.ReportAllocs()
			for b.Loop() {
				o.coveredCut(tc.loss, 1, tc.need, tc.srcs, tc.reps)
			}
		})
	}
}
