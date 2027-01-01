// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/internal/frame"
)

func encodeFieldLine(bwKbit uint32, rttMs, lossQ16, seenQ16 uint16, allKbit uint32) []byte {
	v := binary.BigEndian.AppendUint32(nil, bwKbit)
	v = binary.BigEndian.AppendUint16(v, rttMs)
	v = binary.BigEndian.AppendUint16(v, lossQ16)
	v = binary.BigEndian.AppendUint16(v, seenQ16)
	return binary.BigEndian.AppendUint32(v, allKbit)
}

func TestDeclaredFieldLineBounds(t *testing.T) {
	const wantMaxRate = 10e9 / 8

	t.Run("rejects-zero-bw-or-rtt", func(t *testing.T) {
		l := &Link{}
		if evs := l.declared(frame.FieldLine, encodeFieldLine(0, 50, 0, 0, 0)); len(evs) != 0 || l.Line() != nil {
			t.Fatalf("zero bw: evs=%v line=%+v, want nil/nil", evs, l.Line())
		}
		if evs := l.declared(frame.FieldLine, encodeFieldLine(50_000, 0, 0, 0, 0)); len(evs) != 0 || l.Line() != nil {
			t.Fatalf("zero rtt: evs=%v line=%+v, want nil/nil", evs, l.Line())
		}

		// A valid line is not overwritten by a subsequent malformed declaration.
		if evs := l.declared(frame.FieldLine, encodeFieldLine(50_000, 40, 0, 0, 0)); len(evs) != 1 || evs[0].Type != EventLine {
			t.Fatalf("valid line: evs=%v, want EventLine", evs)
		}
		if evs := l.declared(frame.FieldLine, encodeFieldLine(0, 40, 0, 0, 0)); len(evs) != 0 {
			t.Fatalf("malformed follow-up emitted events: %v", evs)
		}
		if r := l.Line(); r == nil || r.Bandwidth != 50_000*1000/8 || r.MinRTT != 40*time.Millisecond {
			t.Fatalf("valid line clobbered: got %+v", r)
		}
	})

	t.Run("caps-rate-and-filters-extreme-loss", func(t *testing.T) {
		l := &Link{}
		evs := l.declared(frame.FieldLine, encodeFieldLine(math.MaxUint32, 60, 65534, 65535, math.MaxUint32))
		if len(evs) != 1 || evs[0].Type != EventLine {
			t.Fatalf("evs=%v, want EventLine", evs)
		}
		r := l.Line()
		if r == nil {
			t.Fatal("Line() == nil")
		}
		if r.Bandwidth != wantMaxRate {
			t.Fatalf("Bandwidth=%v, want %v", r.Bandwidth, wantMaxRate)
		}
		if r.All != wantMaxRate {
			t.Fatalf("All=%v, want %v", r.All, wantMaxRate)
		}
		if r.Loss != 0 || r.Seen != 0 {
			t.Fatalf("extreme peer loss not filtered: Loss=%v Seen=%v, want 0/0", r.Loss, r.Seen)
		}
	})

	t.Run("preserves-legitimate-high-loss-up-to-80pct", func(t *testing.T) {
		l := &Link{}
		lossQ := uint16(math.Round(0.70 * 65535))
		seenQ := uint16(math.Round(0.80 * 65535))
		evs := l.declared(frame.FieldLine, encodeFieldLine(100_000, 50, lossQ, seenQ, 200_000))
		if len(evs) != 1 || evs[0].Type != EventLine {
			t.Fatalf("evs=%v, want EventLine", evs)
		}
		r := l.Line()
		if r == nil {
			t.Fatal("Line() == nil")
		}
		if r.Bandwidth != 100_000*1000/8 || r.All != 200_000*1000/8 || r.MinRTT != 50*time.Millisecond {
			t.Fatalf("unexpected rate/rtt: %+v", r)
		}
		if math.Abs(r.Loss-0.70) > 1e-4 || math.Abs(r.Seen-0.80) > 1e-4 {
			t.Fatalf("legitimate high loss altered: Loss=%v Seen=%v, want ~0.70/~0.80", r.Loss, r.Seen)
		}
	})
}
