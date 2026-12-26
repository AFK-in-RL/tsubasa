// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestRepairBatchReuse(t *testing.T) {
	with(t, func(kernel string) {
		rng := rand.New(rand.NewSource(42))
		var batch RepairBatch
		for _, size := range []int{1280, 63, 129, 1500, 64} {
			src := make([][]byte, 16)
			for i := range src {
				n := size
				if size%2 != 0 {
					n -= i
				}
				src[i] = make([]byte, n)
				rng.Read(src[i])
			}
			block := NewBlock(src)
			for _, n := range []int{4, 1, 2, 0, 9, 3} {
				dirty := batch.buf[:cap(batch.buf)]
				for i := range dirty {
					dirty[i] = 0xdb
				}
				got := batch.Fill(block, 7, n)
				if len(got) != n {
					t.Fatalf("got %d repairs, want %d", len(got), n)
				}
				for i, r := range got {
					seed, want := block.Repair(7 + i)
					if r.Seed != seed || !bytes.Equal(r.Coded, want) {
						t.Fatalf("%s size=%d n=%d repair=%d", kernel, size, n, i)
					}
				}
			}
		}
	})
}

func BenchmarkRepairBatch(b *testing.B) {
	for _, variable := range []bool{false, true} {
		name := "fixed"
		if variable {
			name = "mixed"
		}
		rng := rand.New(rand.NewSource(42))
		src := make([][]byte, 256)
		for i := range src {
			n := 1280
			if variable {
				n -= i % 7 * 53
			}
			src[i] = make([]byte, n)
			rng.Read(src[i])
		}
		block := NewBlock(src)
		n := Together()
		b.Run(name+"/owned", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				block.Repairs(0, n)
			}
		})
		b.Run(name+"/reuse", func(b *testing.B) {
			var batch RepairBatch
			b.ReportAllocs()
			for b.Loop() {
				batch.Fill(block, 0, n)
			}
		})
	}
}
