// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"fmt"
	"math/rand"
	"testing"
)

func BenchmarkEncode(b *testing.B) {
	cases := []struct {
		k, r  int
		mixed bool
	}{
		{16, 4, false},
		{32, 12, false},
		{64, 24, true},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("K%d_R%d_mixed=%v", tc.k, tc.r, tc.mixed)
		b.Run(name, func(b *testing.B) {
			rng := rand.New(rand.NewSource(42))
			src := make([][]byte, tc.k)
			for i := range src {
				src[i] = make([]byte, 1200)
				rng.Read(src[i])
			}
			enc := NewEncoder()
			enc.Mixed = tc.mixed
			b.ReportAllocs()
			b.SetBytes(int64(tc.k * 1200))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, s := range src {
					enc.AddSource(s)
				}
				_, _ = enc.Seal(tc.r)
			}
		})
	}
}

func BenchmarkDecode(b *testing.B) {
	cases := []struct {
		k, lost int
		mixed   bool
	}{
		{16, 4, false},
		{32, 10, false},
		{64, 20, true},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("K%d_Lost%d_mixed=%v", tc.k, tc.lost, tc.mixed)
		b.Run(name, func(b *testing.B) {
			rng := rand.New(rand.NewSource(99))
			src := make([][]byte, tc.k)
			for i := range src {
				src[i] = make([]byte, 1200)
				rng.Read(src[i])
			}
			enc := NewEncoder()
			enc.Mixed = tc.mixed
			for _, s := range src {
				enc.AddSource(s)
			}
			metas, coded := enc.Seal(tc.lost)
			b.ReportAllocs()
			b.SetBytes(int64(tc.k * 1200))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				dec := NewDecoder(1)
				for idx := tc.lost; idx < tc.k; idx++ {
					dec.AddSource(0, idx, src[idx])
				}
				var got int
				for r := range metas {
					got += len(dec.AddRepair(metas[r], coded[r]))
				}
				if got != tc.lost {
					b.Fatalf("decoded %d, want %d", got, tc.lost)
				}
			}
		})
	}
}
