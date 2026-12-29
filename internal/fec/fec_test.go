// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"math/rand"
	"testing"
	"time"
)

func TestGFInverse(t *testing.T) {
	for a := 1; a < 256; a++ {
		if got := gmul(byte(a), ginv(byte(a))); got != 1 {
			t.Fatalf("%d * inv(%d) = %d, want 1", a, a, got)
		}
	}
}

// event is either a source (idx) or a repair (r).
type event struct {
	isRepair bool
	n        int
}

func TestEncodeDecodeRandomAndBurstLoss(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for trial := 0; trial < 3000; trial++ {
		k := 1 + rng.Intn(16)
		maxLen := 200
		if trial%3 == 0 {
			maxLen = 1300 // exercise bulk-sized symbols too
		}
		srcs := make([][]byte, k)
		for i := range srcs {
			srcs[i] = make([]byte, 1+rng.Intn(maxLen))
			rng.Read(srcs[i])
		}

		enc := NewEncoder()
		for _, s := range srcs {
			enc.AddSource(s)
		}
		loss := rng.Intn(k + 1) // lose 0..k sources
		repairs := loss + 2     // enough repairs to recover, with slack for independence
		metas, coded := enc.Seal(repairs)

		lost := make(map[int]bool)
		if loss > 0 {
			if rng.Intn(2) == 0 { // burst loss
				start := rng.Intn(k)
				for j := 0; j < loss && start+j < k; j++ {
					lost[start+j] = true
				}
			} else { // scattered loss
				for len(lost) < loss {
					lost[rng.Intn(k)] = true
				}
			}
		}

		// Deliver surviving sources and all repairs, in random order.
		var events []event
		for i := 0; i < k; i++ {
			if !lost[i] {
				events = append(events, event{false, i})
			}
		}
		for r := range metas {
			events = append(events, event{true, r})
		}
		rng.Shuffle(len(events), func(a, b int) { events[a], events[b] = events[b], events[a] })

		got := make(map[int][]byte)
		dec := NewDecoder(0)
		for _, ev := range events {
			var rec []Recovered
			if ev.isRepair {
				rec = dec.AddRepair(metas[ev.n], coded[ev.n])
			} else {
				rec = dec.AddSource(0, ev.n, srcs[ev.n])
			}
			for _, r := range rec {
				got[r.Idx] = r.Payload
			}
		}

		for i := 0; i < k; i++ {
			if !bytes.Equal(got[i], srcs[i]) {
				t.Fatalf("trial %d (k=%d loss=%d): source %d not recovered (got %d B, want %d B)",
					trial, k, loss, i, len(got[i]), len(srcs[i]))
			}
		}
	}
}

// All sources lost; recovery must come purely from repairs.
func TestRecoverFromRepairsOnly(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	const k = 10
	srcs := make([][]byte, k)
	enc := NewEncoder()
	for i := range srcs {
		srcs[i] = make([]byte, 1+rng.Intn(300))
		rng.Read(srcs[i])
		enc.AddSource(srcs[i])
	}
	metas, coded := enc.Seal(k + 2) // every source lost -> need >= k repairs

	got := make(map[int][]byte)
	dec := NewDecoder(0)
	for r := range metas {
		for _, rec := range dec.AddRepair(metas[r], coded[r]) {
			got[rec.Idx] = rec.Payload
		}
	}
	for i := 0; i < k; i++ {
		if !bytes.Equal(got[i], srcs[i]) {
			t.Fatalf("source %d not recovered from repairs alone", i)
		}
	}
}

// Too few repairs: the decoder must not crash or emit wrong data.
func TestUnrecoverableIsSafe(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const k = 8
	srcs := make([][]byte, k)
	enc := NewEncoder()
	for i := range srcs {
		srcs[i] = make([]byte, 1+rng.Intn(100))
		rng.Read(srcs[i])
		enc.AddSource(srcs[i])
	}
	metas, coded := enc.Seal(1) // 1 repair, but we will lose 3 sources -> unrecoverable

	dec := NewDecoder(0)
	delivered := make(map[int]bool)
	for i := 3; i < k; i++ { // deliver sources 3..k-1 (lose 0,1,2)
		for _, r := range dec.AddSource(0, i, srcs[i]) {
			delivered[r.Idx] = true
		}
	}
	for _, r := range dec.AddRepair(metas[0], coded[0]) {
		delivered[r.Idx] = true
	}
	for i := 0; i < 3; i++ { // unrecoverable -> must not be (wrongly) delivered
		if delivered[i] {
			t.Fatalf("lost source %d wrongly delivered with insufficient repairs", i)
		}
	}
	for i := 3; i < k; i++ { // received ones must be delivered
		if !delivered[i] {
			t.Fatalf("received source %d not delivered", i)
		}
	}
}

// A peer that tags a source with an index beyond the generation's declared k (or
// beyond any plausible generation) must never panic the decoder when it solves.
func TestDecoderRejectsOutOfRangeIndex(t *testing.T) {
	dec := NewDecoder(0)
	// Source arrives before any repair with a wild index; a later repair fixes k
	// small. trySolve must not index row[99] out of range.
	dec.AddSource(0, 99, []byte("x"))
	for _, r := range dec.AddRepair(RepairMeta{Gen: 0, K: 3, E: 10, Seed: 12345}, make([]byte, 10)) {
		if r.Idx < 0 || r.Idx >= 3 {
			t.Fatalf("decoder emitted out-of-range idx %d", r.Idx)
		}
	}
	// A source beyond k once k is known is dropped silently.
	dec.AddSource(0, 50, []byte("y"))
	// An index past the hard cap is rejected outright (no map bloat).
	if got := dec.AddSource(1, MaxGenK+5, []byte("z")); got != nil {
		t.Fatalf("source past MaxGenK should be dropped, got %v", got)
	}
}

// Repairs whose K/E disagree within a generation, or whose coded length does not
// match E, or whose dimensions are implausible, must be rejected rather than
// panic in solve.
func TestDecoderRejectsInconsistentRepairDims(t *testing.T) {
	dec := NewDecoder(0)
	dec.AddRepair(RepairMeta{Gen: 1, K: 3, E: 10, Seed: 1}, make([]byte, 10))           // establishes k=3,e=10
	dec.AddRepair(RepairMeta{Gen: 1, K: 3, E: 20, Seed: 2}, make([]byte, 20))           // inconsistent e -> dropped
	dec.AddRepair(RepairMeta{Gen: 1, K: 3, E: 10, Seed: 3}, make([]byte, 5))            // coded len != E -> dropped
	dec.AddRepair(RepairMeta{Gen: 2, K: MaxGenK + 1, E: 10, Seed: 4}, make([]byte, 10)) // k too large -> dropped
	dec.AddRepair(RepairMeta{Gen: 3, K: 0, E: 10, Seed: 5}, make([]byte, 10))           // k=0 -> dropped
}

func TestDecoderDeduplicatesAndBoundsRepairs(t *testing.T) {
	dec := NewDecoder(0)
	meta := RepairMeta{Gen: 7, K: 4, E: 8, Seed: 11}
	coded := make([]byte, meta.E)
	dec.AddRepair(meta, coded)
	for i := 0; i < 100; i++ {
		dec.AddRepair(meta, coded)
	}
	gs := dec.gens[meta.Gen]
	if len(gs.repairs) != 1 || len(gs.repairIDs) != 1 {
		t.Fatalf("duplicate equation grew state to repairs=%d ids=%d, want 1/1", len(gs.repairs), len(gs.repairIDs))
	}

	max := int(meta.K) + 8
	gs.repairs = make([]repairRow, max) // model a full-rank-resistant generation
	meta.Seed = 99
	dec.AddRepair(meta, coded)
	if len(gs.repairs) != max {
		t.Fatalf("repair state grew past cap: got %d, want %d", len(gs.repairs), max)
	}
}

// A generation decodes from exactly as many repairs as it lost symbols, however
// many that is: repair equations are independent. Seeds in an arithmetic
// progression with the GF(2)-linear coefficients of genCoeffs made a score of
// repairs dependent more often than not, and more than 33 always; hashed seeds
// keep genCoeffs independent up to some 30 repairs, and the mixed coefficients
// beyond.
func TestExactlyEnoughRepairsDecode(t *testing.T) {
	cases := []struct {
		mixed bool
		lost  []int
	}{
		{false, []int{1, 4, 8, 16, 24}},
		{true, []int{1, 8, 24, 48, 80}},
	}
	for _, cs := range cases {
		for _, m := range cs.lost {
			const k, trials = 100, 200
			rng := rand.New(rand.NewSource(int64(m)))
			ok := 0
			for trial := 0; trial < trials; trial++ {
				src := make([][]byte, k)
				for i := range src {
					src[i] = make([]byte, 100+rng.Intn(600))
					rng.Read(src[i])
				}
				enc := NewEncoder()
				enc.Mixed = cs.mixed
				for _, s := range src {
					enc.AddSource(s)
				}
				metas, coded := enc.Seal(m)
				lost := rng.Perm(k)[:m]
				gone := make(map[int]bool, m)
				for _, i := range lost {
					gone[i] = true
				}
				dec := NewDecoder(1)
				for i, s := range src {
					if !gone[i] {
						dec.AddSource(0, i, s)
					}
				}
				got := 0
				for r := range metas {
					for _, rec := range dec.AddRepair(metas[r], coded[r]) {
						if rec.Reconstructed && bytes.Equal(rec.Payload, src[rec.Idx]) {
							got++
						}
					}
				}
				if got == m {
					ok++
				}
			}
			// Random equations over GF(256) are dependent some 0.4 % of the time.
			t.Logf("mixed %v, %d of %d lost: decoded %d of %d from exactly %d repairs", cs.mixed, m, k, ok, trials, m)
			if ok < trials*97/100 {
				t.Errorf("mixed %v, %d of %d lost: decoded %d of %d generations from exactly enough repairs", cs.mixed, m, k, ok, trials)
			}
		}
	}
}

// Reusing one Encoder across generations must keep earlier generations' repair
// bytes independent from later sources, preserve full-slice bounds across
// repairs, handle varying source counts and sizes (including empty payloads),
// and keep retained generations isolated for MoreRepairs.
func TestEncoderReuseAcrossGenerations(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	enc := NewEncoder()
	type saved struct {
		gen   uint32
		srcs  [][]byte
		metas []RepairMeta
		coded [][]byte
	}
	checkRecover := func(label string, g saved, extraMeta []RepairMeta, extraCoded [][]byte) {
		t.Helper()
		dec := NewDecoder(4)
		for i := 2; i < len(g.srcs); i++ {
			dec.AddSource(g.gen, i, g.srcs[i])
		}
		got := make(map[int][]byte)
		feed := func(metas []RepairMeta, coded [][]byte) {
			for r := range metas {
				for _, rec := range dec.AddRepair(metas[r], coded[r]) {
					got[rec.Idx] = rec.Payload
				}
			}
		}
		feed(g.metas, g.coded)
		feed(extraMeta, extraCoded)
		for i := 0; i < 2; i++ {
			v, ok := got[i]
			if !ok || !bytes.Equal(v, g.srcs[i]) {
				t.Fatalf("%s gen %d: source %d not recovered (ok=%v)", label, g.gen, i, ok)
			}
		}
	}

	var gens []saved
	for gen := uint32(0); gen < 4; gen++ {
		k := 8 - int(gen%3)*2
		srcs := make([][]byte, k)
		for i := range srcs {
			if gen == 2 && i == 0 {
				srcs[i] = nil // empty payload
			} else {
				srcs[i] = make([]byte, 50+rng.Intn(1200))
				rng.Read(srcs[i])
			}
			enc.AddSource(srcs[i])
		}
		metas, coded := enc.Seal(3)
		// Appending to one repair slice must not overwrite the next repair.
		_ = append(coded[0], 0xff)
		gens = append(gens, saved{gen, srcs, metas, coded})
	}
	for _, g := range gens {
		checkRecover("reuse", g, nil, nil)
	}

	// Enabling retention after reuse must isolate kept generations for MoreRepairs.
	enc.SetRetention(4, 0, 0)
	var kept []saved
	for gen := 0; gen < 3; gen++ {
		srcs := make([][]byte, 6)
		var gID uint32
		for i := range srcs {
			srcs[i] = make([]byte, 100+rng.Intn(900))
			rng.Read(srcs[i])
			gID, _ = enc.AddSource(srcs[i])
		}
		metas, coded := enc.Seal(1)
		kept = append(kept, saved{gID, srcs, metas, coded})
	}
	for _, g := range kept {
		moreMeta, moreCoded := enc.MoreRepairs(g.gen, 2)
		if len(moreMeta) != 2 || len(moreCoded) != 2 {
			t.Fatalf("retained gen %d: MoreRepairs returned %d/%d, want 2", g.gen, len(moreMeta), len(moreCoded))
		}
		checkRecover("retained", g, moreMeta, moreCoded)
	}
}

// An encoder's repairs are what the field makes of its sources, with every
// kernel: of one length, of several, of a length each, some or all of them
// empty, for every count of repairs around the kernels' groups.
func TestRepairsAreTheFieldsSums(t *testing.T) {
	rng := rand.New(rand.NewSource(18))
	with(t, func(name string) {
		for _, lens := range [][]int{{1302}, {0}, {1302, 0}, {1302, 1302, 40}, {5, 700, 1302, 1301, 64, 62, 1}} {
			for _, k := range []int{1, 2, 5, 33} {
				src := make([][]byte, k)
				for i := range src {
					b := make([]byte, 1400)
					rng.Read(b)
					src[i] = b[:lens[i%len(lens)]] // others' bytes after it, as in a buffer used again
				}
				e := symbolSize(src)
				for n := 1; n <= 9; n++ {
					metas, coded := encodeRepairs(7, 3, n, src, e, true)
					for i, c := range coded {
						want := make([]byte, e)
						f := coeffsFor(metas[i].Seed, k, true)
						for j, sym := range padded(src, e) {
							for x, v := range sym {
								want[x] ^= product(f[j], v)
							}
						}
						if !bytes.Equal(c, want) {
							t.Fatalf("%s, %d sources of %v bytes: repair %d of %d differs", name, k, lens, i, n)
						}
					}
				}
			}
		}
	})
}

func TestCombineZeroAllocs(t *testing.T) {
	rng := rand.New(rand.NewSource(31))
	const k, l = 32, 1200
	src := make([][]byte, k)
	for i := range src {
		src[i] = make([]byte, l)
		rng.Read(src[i])
	}
	coeffs := genCoeffsMixed(19, k)
	fieldSum := func(syms [][]byte, cs []byte) []byte {
		want := make([]byte, symbolSize(syms))
		for j, sym := range padded(syms, len(want)) {
			for x, v := range sym {
				want[x] ^= product(cs[j], v)
			}
		}
		return want
	}
	want := fieldSum(src, coeffs)
	dst := wideBuf(len(want))
	// Also cover >4 distinct lengths so both the sumBy and addSymbol fallback run.
	mixLens := []int{0, 64, 128, 255, 300, 600, 1200}
	mix := make([][]byte, len(mixLens))
	for i, ml := range mixLens {
		mix[i] = make([]byte, ml)
		rng.Read(mix[i])
	}
	mixWant := fieldSum(mix, coeffs[:len(mix)])
	mixDst := wideBuf(len(mixWant))
	with(t, func(name string) {
		clear(dst)
		combine(dst, src, coeffs)
		if !bytes.Equal(dst, want) {
			t.Fatalf("%s: combine differs from field sum", name)
		}
		if allocs := testing.AllocsPerRun(50, func() { combine(dst, src, coeffs) }); allocs != 0 {
			t.Fatalf("%s: combine allocated %.1f times/op, want 0", name, allocs)
		}
		clear(mixDst)
		combine(mixDst, mix, coeffs[:len(mix)])
		if !bytes.Equal(mixDst, mixWant) {
			t.Fatalf("%s: mixed-length combine differs from field sum", name)
		}
	})
}

func BenchmarkAlongCombine(b *testing.B) {
	rng := rand.New(rand.NewSource(31))
	const k, l = 32, 1200
	src := make([][]byte, k)
	for i := range src {
		src[i] = make([]byte, l)
		rng.Read(src[i])
	}
	coeffs := genCoeffsMixed(19, k)
	dst := wideBuf(symbolSize(src))
	b.ReportAllocs()
	for b.Loop() {
		combine(dst, src, coeffs)
	}
}

// Block repairs and Rebuild match the field across every kernel at column
// boundaries (exact 64/128 multiples, overlap thresholds, unaligned tails)
// and across 32-source chunk boundaries.
func TestBlockAndRebuildMatchField(t *testing.T) {
	rng := rand.New(rand.NewSource(29))
	with(t, func(name string) {
		for _, l := range []int{64, 96, 128, 192, 255} {
			for _, k := range []int{5, 32, 33, 65} {
				src := make([][]byte, k)
				for i := range src {
					b := make([]byte, l+17)
					rng.Read(b)
					src[i] = b[:l]
				}
				blk := NewBlock(src)
				var all []Repair
				for _, n := range []int{4, 3, 1} {
					reps := blk.Repairs(len(all), n)
					for i, rep := range reps {
						want := make([]byte, blk.E())
						f := coeffsFor(rep.Seed, k, true)
						for j, sym := range padded(src, blk.E()) {
							for x, v := range sym {
								want[x] ^= product(f[j], v)
							}
						}
						if !bytes.Equal(rep.Coded, want) {
							t.Fatalf("%s k=%d l=%d n=%d rep=%d: coded differs", name, k, l, n, i)
						}
						all = append(all, Repair{Seed: rep.Seed, Coded: append([]byte(nil), rep.Coded...)})
					}
				}
				have := append([][]byte(nil), src...)
				miss := []int{0, k / 3, k / 2, k - 1}
				for _, idx := range miss {
					have[idx] = nil
				}
				got := make(map[int][]byte, len(miss))
				if !Rebuild(have, all, blk.E(), func(idx int, sym []byte) { got[idx] = append([]byte(nil), sym...) }) {
					t.Fatalf("%s k=%d l=%d: Rebuild failed", name, k, l)
				}
				for _, idx := range miss {
					if !bytes.Equal(got[idx], src[idx]) {
						t.Fatalf("%s k=%d l=%d: rebuilt source %d differs", name, k, l, idx)
					}
				}
			}
		}
	})
}

func BenchmarkBlockRepairs(b *testing.B) {
	for _, tc := range []struct {
		name string
		k    int
	}{{"64x1398", 64}, {"256x1398", 256}} {
		b.Run(tc.name, func(b *testing.B) {
			rng := rand.New(rand.NewSource(29))
			src := make([][]byte, tc.k)
			for i := range src {
				src[i] = make([]byte, 1398)
				rng.Read(src[i])
			}
			blk := NewBlock(src)
			blk.Repairs(0, 4)
			b.ReportAllocs()
			for b.Loop() {
				blk.Repairs(0, 4)
			}
		})
	}
}

func TestCombineMatchesField(t *testing.T) {
	rng := rand.New(rand.NewSource(37))
	cases := []struct {
		name string
		k    int
		lens []int
	}{
		{"uniform", 32, []int{1200}},
		{"2len", 32, []int{1200, 64}},
		{"5len", 32, []int{1200, 800, 400, 128, 64}},
		{"empty", 8, []int{0}},
		{"withEmpty", 16, []int{1200, 0, 64}},
	}
	for _, tc := range cases {
		src := make([][]byte, tc.k)
		for i := range src {
			src[i] = make([]byte, tc.lens[i%len(tc.lens)])
			rng.Read(src[i])
		}
		coeffs := genCoeffsMixed(23, tc.k)
		e := symbolSize(src)
		initDst := make([]byte, e)
		rng.Read(initDst)
		want := append([]byte(nil), initDst...)
		for j, sym := range padded(src, e) {
			for x, v := range sym {
				want[x] ^= product(coeffs[j], v)
			}
		}
		dst := wideBuf(e)
		with(t, func(name string) {
			copy(dst, initDst)
			combine(dst, src, coeffs)
			if !bytes.Equal(dst, want) {
				t.Fatalf("%s/%s: combine differs from field sum", tc.name, name)
			}
			if best == nil || !best.one {
				if allocs := testing.AllocsPerRun(50, func() { combine(dst, src, coeffs) }); allocs != 0 {
					t.Fatalf("%s/%s: combine allocated %.1f times/op, want 0", tc.name, name, allocs)
				}
			}
		})
	}
}

func BenchmarkAlongCombineMixed(b *testing.B) {
	cases := []struct {
		name string
		lens []int
	}{
		{"uniform", []int{1200}},
		{"2len", []int{1200, 64}},
		{"5len", []int{1200, 800, 400, 128, 64}},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			rng := rand.New(rand.NewSource(37))
			const k = 32
			src := make([][]byte, k)
			for i := range src {
				src[i] = make([]byte, tc.lens[i%len(tc.lens)])
				rng.Read(src[i])
			}
			coeffs := genCoeffsMixed(23, k)
			dst := wideBuf(symbolSize(src))
			rng.Read(dst)
			b.ReportAllocs()
			for b.Loop() {
				combine(dst, src, coeffs)
			}
		})
	}
}

// Block repairs and Rebuild match the field across every kernel at 16/32/64-byte
// and tail boundaries, including misaligned length-prefixed sources and filtered
// groups with a single surviving source.
func TestShortBlockAndRebuildMatchField(t *testing.T) {
	rng := rand.New(rand.NewSource(29))
	with(t, func(name string) {
		check := func(lens, miss []int) {
			src := make([][]byte, len(lens))
			for i, l := range lens {
				b := make([]byte, l+17)
				rng.Read(b)
				src[i] = b[1 : 1+l : 1+l]
			}
			blk := NewBlock(src)
			if best != nil && best.group > 0 && blk.Copied() {
				t.Fatalf("%s k=%d e=%d: expected zero-copy block", name, len(src), blk.E())
			}
			var all []Repair
			for _, n := range []int{4, 2, 1} {
				reps := blk.Repairs(len(all), n)
				for i, rep := range reps {
					want := make([]byte, blk.E())
					f := coeffsFor(rep.Seed, len(src), true)
					for j, sym := range padded(src, blk.E()) {
						for x, v := range sym {
							want[x] ^= product(f[j], v)
						}
					}
					if !bytes.Equal(rep.Coded, want) {
						t.Fatalf("%s k=%d e=%d n=%d rep=%d: coded differs", name, len(src), blk.E(), n, i)
					}
					all = append(all, Repair{Seed: rep.Seed, Coded: append([]byte(nil), rep.Coded...)})
				}
			}
			have := append([][]byte(nil), src...)
			for _, idx := range miss {
				have[idx] = nil
			}
			got := make(map[int][]byte, len(miss))
			if !Rebuild(have, all, blk.E(), func(idx int, sym []byte) { got[idx] = append([]byte(nil), sym...) }) {
				t.Fatalf("%s k=%d e=%d: Rebuild failed", name, len(src), blk.E())
			}
			for _, idx := range miss {
				if !bytes.Equal(got[idx], src[idx]) {
					t.Fatalf("%s k=%d e=%d: rebuilt source %d differs", name, len(src), blk.E(), idx)
				}
			}
		}
		for _, l := range []int{15, 16, 17, 31, 32, 33, 63, 64, 65, 255} {
			for _, k := range []int{3, 5, 32, 65} {
				lens := make([]int, k)
				for i := range lens {
					lens[i] = l
				}
				var miss []int
				for _, idx := range []int{0, k / 3, k / 2, k - 1} {
					if len(miss) == 0 || idx != miss[len(miss)-1] {
						miss = append(miss, idx)
					}
				}
				check(lens, miss)
			}
		}
		// Mixed lengths (<= 4 distinct) so length-filtered sumRuns sees a single
		// surviving source at 15/17/31/33/65-byte boundaries alongside 16-byte runs.
		check([]int{17, 16, 16, 16, 31, 65, 16}, []int{1, 2, 3, 6})
		check([]int{15, 16, 16, 16, 33}, []int{1, 2, 3})
	})
}

func BenchmarkShortBlockRepairs(b *testing.B) {
	for _, tc := range []struct {
		name string
		k, l int
	}{
		{"64x16", 64, 16},
		{"64x31", 64, 31},
		{"64x1398", 64, 1398},
		{"256x1398", 256, 1398},
	} {
		b.Run(tc.name, func(b *testing.B) {
			rng := rand.New(rand.NewSource(29))
			src := make([][]byte, tc.k)
			for i := range src {
				src[i] = make([]byte, tc.l)
				rng.Read(src[i])
			}
			blk := NewBlock(src)
			blk.Repairs(0, 4)
			b.ReportAllocs()
			for b.Loop() {
				blk.Repairs(0, 4)
			}
		})
	}
}

// coeffsFor returns the coefficient row of a repair under either scheme.
func coeffsFor(seed uint32, n int, mixed bool) []byte {
	out := make([]byte, n)
	fillCoeffs(out, seed, mixed)
	return out
}

// genCoeffsMixed derives n non-zero coefficients through splitmix64.
func genCoeffsMixed(seed uint32, n int) []byte {
	out := make([]byte, (n+7)&^7)
	fillCoeffsMixed(out, seed)
	return out[:n]
}

// with runs f with each kernel in use in turn, and with none.
func with(t *testing.T, f func(name string)) {
	t.Helper()
	old := best
	defer func() { best = old }()
	best = nil
	f("table")
	for _, k := range kernels {
		if !k.usable {
			continue
		}
		best = &k
		f(k.name)
		if k.many != nil { // that as well where it does not pay
			k.from = 0
			f(k.name + " for any number")
		}
	}
}

// product is the field's product by logarithms: what the table and the
// kernels are checked against, and neither of them.
func product(c, x byte) byte {
	if c == 0 || x == 0 {
		return 0
	}
	return gfExp[int(gfLog[c])+int(gfLog[x])]
}

func TestAlongForgetReleasesScratch(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	pkt := make([]byte, 64)

	var s Sent
	var c Came
	for i := range 8 {
		at := t0.Add(time.Duration(i) * time.Millisecond)
		s.Add(pkt, at)
		if i > 1 {
			c.Source(uint32(i), pkt, at)
		}
	}
	h, coded := s.Repair(7, 8, 0.2, 32)
	if coded == nil {
		t.Fatal("Sent.Repair returned nil")
	}
	// Non-expired Sent keeps ring and src intact.
	s.Forget(t0.Add(6 * time.Millisecond))
	if s.ring == nil || s.src == nil {
		t.Fatalf("non-expired Sent.Forget cleared state: ring=%v src=%v", s.ring != nil, s.src != nil)
	}
	// Expired Sent clears both ring and src.
	s.Forget(t0.Add(7 * time.Millisecond))
	if s.ring != nil || s.src != nil {
		t.Errorf("expired Sent.Forget retained state: ring=%v src=%v", s.ring != nil, s.src != nil)
	}

	// Came with unresolved missing packets keeps ring and src intact.
	if got := c.Repair(7, h, coded, t0.Add(8*time.Millisecond)); len(got) != 0 {
		t.Fatalf("Came.Repair recovered %d packets with 2 missing, want 0", len(got))
	}
	if len(c.src) == 0 {
		t.Fatal("precondition: Came.Repair did not populate c.src")
	}
	c.Forget()
	if c.ring == nil || c.src == nil {
		t.Fatalf("unresolved Came.Forget cleared state: ring=%v src=%v", c.ring != nil, c.src != nil)
	}

	// Once the remaining missing packet is resolved, Came.Forget clears both ring and src.
	if _, _, more := c.Source(1, pkt, t0.Add(9*time.Millisecond)); len(more) != 1 {
		t.Fatalf("Came.Source recovered %d packets, want 1", len(more))
	}
	c.Forget()
	if c.ring != nil || c.src != nil {
		t.Errorf("idle Came.Forget retained state: ring=%v src=%v", c.ring != nil, c.src != nil)
	}
}
