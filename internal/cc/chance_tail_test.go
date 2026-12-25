// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package cc

import (
	"math"
	"testing"
)

func TestBinomAtLeastMatchesRow(t *testing.T) {
	var scratch []float64
	for _, n := range []int{1, 2, 7, 32, 255, 512, 16, 1032} {
		for _, q := range []float64{0.0005, 0.2, 0.5, 0.8, 0.99995, math.Nextafter(1, 0)} {
			row := BinomRow(nil, n, q)
			var want, got float64
			for need := n; need > 0; need-- {
				want += row[need]
				scratch, got = BinomAtLeast(scratch, n, q, need)
				if math.Float64bits(got) != math.Float64bits(want) {
					t.Fatalf("n=%d q=%g need=%d: got %.17g, want %.17g", n, q, need, got, want)
				}
			}
		}
	}
}
