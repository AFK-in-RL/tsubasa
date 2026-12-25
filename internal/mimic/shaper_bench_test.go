// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package mimic

import (
	"crypto/rand"
	"testing"
)

func BenchmarkDataShaperWrap(b *testing.B) {
	psk := make([]byte, 32)
	_, _ = rand.Read(psk)
	pkt := make([]byte, 12+1200)
	_, _ = rand.Read(pkt)

	for _, tc := range []struct {
		name   string
		client bool
	}{
		{"client", true},
		{"server", false},
	} {
		ds := NewDataShaper(psk, tc.client)
		b.Run(tc.name+"/Wrap", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = ds.Wrap(pkt)
			}
		})
		b.Run(tc.name+"/WrapTo", func(b *testing.B) {
			dst := make([]byte, 0, ds.Overhead()+len(pkt))
			b.ReportAllocs()
			for b.Loop() {
				_ = ds.WrapTo(dst[:0], pkt)
			}
		})
		b.Run(tc.name+"/WrapIn", func(b *testing.B) {
			ov := ds.Overhead()
			buf := make([]byte, ov+len(pkt))
			copy(buf[ov:], pkt)
			b.ReportAllocs()
			for b.Loop() {
				_ = ds.WrapIn(buf, ov, len(pkt))
			}
		})
	}
}
