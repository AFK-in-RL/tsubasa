// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !purego

package fec

import (
	"math"
	"runtime/debug"
	"sync"
	"testing"

	"github.com/AFK-in-RL/tsubasa/memory"
)

func TestSettleLeavesMemoryUnasked(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	defer func() {
		debug.SetMemoryLimit(prev)
		short = sync.OnceValue(memory.Short)
		Rest()
	}()

	debug.SetMemoryLimit(math.MaxInt64)
	short = sync.OnceValue(memory.Short)
	Rest()

	var from int
	settle(&from, 5, 32, 1)
	Rest()

	debug.SetMemoryLimit(64 << 20)
	scratch(forCoeffs, 64).release()
	if scratchKept[forCoeffs].Load() == nil {
		t.Fatal("settle fixed memory.Short before the memory limit was set")
	}
}
