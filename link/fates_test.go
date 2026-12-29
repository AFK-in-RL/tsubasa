// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"math"
	"testing"

	"github.com/AFK-in-RL/tsubasa/internal/fec"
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
