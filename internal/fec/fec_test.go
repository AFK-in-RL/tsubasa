// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"math/rand"
	"slices"
	"testing"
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

// A Block's repairs are what the field makes of its sources with every kernel,
// including when more than four distinct source lengths are present.
func TestBlockRepairsAreTheFieldsSums(t *testing.T) {
	rng := rand.New(rand.NewSource(19))
	distinct32 := make([]int, 32)
	for i := range distinct32 {
		distinct32[i] = 17 + i*37
	}
	distinct32PlusDom := append(append([]int(nil), distinct32...),
		1302, 1302, 1302, 1302, 1302, 1302, 1302, 1302)
	fourDomPlus6Outliers := []int{
		1302, 700, 64, 5, 1302, 700, 64, 5, 1302, 700, 64, 5,
		11, 22, 33, 44, 55, 66,
	}

	// Check blockLengths invariants across 0, 1, 4, 5, >4 outliers, and 32 distinct lengths.
	for _, tc := range []struct {
		name     string
		lens     []int
		wantRest bool
		wantN    int // >=0 checks exact n; -1 checks 0 <= n <= 4
	}{
		{"empty", nil, false, 0},
		{"all_zero", []int{0, 0, 0}, false, 0},
		{"one_len", []int{1302, 0, 1302}, false, 1},
		{"four_lens", []int{1302, 700, 64, 5, 700, 0}, false, 4},
		{"five_equal", []int{10, 20, 30, 40, 50}, true, 0},
		{"five_rare_first", []int{1, 2, 3, 4, 1302, 1302, 1302}, true, -1},
		{"four_dom_plus_6_outliers", fourDomPlus6Outliers, true, -1},
		{"32_distinct", distinct32, true, -1},
		{"32_distinct_plus_dom", distinct32PlusDom, true, -1},
	} {
		src := make([][]byte, len(tc.lens))
		for i, l := range tc.lens {
			src[i] = make([]byte, l)
		}
		seen, n, rest := blockLengths(src)
		if rest != tc.wantRest {
			t.Fatalf("%s: blockLengths rest = %v, want %v", tc.name, rest, tc.wantRest)
		}
		if tc.wantN >= 0 && n != tc.wantN || n < 0 || n > len(seen) {
			t.Fatalf("%s: blockLengths n = %d, want %d", tc.name, n, tc.wantN)
		}
		for i := range n {
			if seen[i] <= 0 {
				t.Fatalf("%s: blockLengths seen[%d] = %d, want > 0", tc.name, i, seen[i])
			}
			for j := i + 1; j < n; j++ {
				if seen[i] == seen[j] {
					t.Fatalf("%s: duplicate length %d in %v", tc.name, seen[i], seen[:n])
				}
			}
		}
		if !rest {
			for _, l := range tc.lens {
				if l > 0 && !slices.Contains(seen[:n], l) {
					t.Fatalf("%s: rest=false missed length %d in %v", tc.name, l, seen[:n])
				}
			}
		}
	}

	refRepair := func(syms [][]byte, seed uint32, e int) []byte {
		want := make([]byte, e)
		f := coeffsFor(seed, len(syms), true)
		for j, sym := range syms {
			for x, v := range sym {
				want[x] ^= product(f[j], v)
			}
		}
		return want
	}

	with(t, func(name string) {
		cases := []struct {
			lens     []int
			ks       []int
			exactCap bool
			rebuild  bool
		}{
			{[]int{1302}, []int{0, 1, 2, 5, 33}, false, false},
			{[]int{0}, []int{1, 5}, false, false},
			{[]int{1302, 0}, []int{2, 5}, false, false},
			{[]int{1302, 700, 64, 5}, []int{4, 12}, true, true},
			{[]int{5, 700, 1302, 1301, 64, 62, 1}, []int{5, 33}, false, false},
			{[]int{1, 2, 3, 4, 1302, 1302, 1302, 1302, 1302, 1302}, []int{5, 16}, false, true},
			{fourDomPlus6Outliers, []int{len(fourDomPlus6Outliers)}, false, true},
			{distinct32, []int{32}, true, true},
			{distinct32PlusDom, []int{len(distinct32PlusDom)}, false, true},
		}
		for _, tc := range cases {
			for _, k := range tc.ks {
				src := make([][]byte, k)
				orig := make([][]byte, k)
				for i := range src {
					l := tc.lens[i%len(tc.lens)]
					if tc.exactCap {
						b := make([]byte, l)
						rng.Read(b)
						src[i] = b
					} else {
						b := make([]byte, 1400)
						rng.Read(b)
						src[i] = b[:l] // others' bytes after it, as in a buffer used again
					}
					orig[i] = bytes.Clone(src[i])
				}
				blk := NewBlock(src)
				if best != nil && best.group > 0 && blk.Copied() {
					t.Fatalf("%s, %d sources of %v: Copied() = true, want false", name, k, tc.lens)
				}
				for i, s := range src {
					if !bytes.Equal(blk.Source(i), s) {
						t.Fatalf("%s, %d sources of %v: Source(%d) mismatch", name, k, tc.lens, i)
					}
				}
				e := blk.E()
				syms := padded(src, e)

				// Single Repair returns an independent clone across subsequent Repairs calls.
				singleSeed, singleCoded := blk.Repair(77)
				wantSingle := refRepair(syms, singleSeed, e)
				if !bytes.Equal(singleCoded, wantSingle) {
					t.Fatalf("%s, %d sources: Repair(77) differs", name, k)
				}

				for _, n := range []int{1, 2, 4, 5, 9, 3} {
					reps := blk.Repairs(n, n)
					for i, rep := range reps {
						if want := refRepair(syms, rep.Seed, e); !bytes.Equal(rep.Coded, want) {
							t.Fatalf("%s, %d sources of %v: repair %d of %d differs", name, k, tc.lens, i, n)
						}
					}
				}
				if !bytes.Equal(singleCoded, wantSingle) {
					t.Fatalf("%s, %d sources: Repair(77) buffer overwritten by subsequent Repairs", name, k)
				}

				// Full-rank Rebuild from a mix of Repairs (cloned across calls) and Repair.
				if tc.rebuild && k >= 4 {
					drop := []int{0, 1, k - 2, k - 1}
					have := make([][]byte, k)
					copy(have, src)
					for _, idx := range drop {
						have[idx] = nil
					}
					batch := blk.Repairs(200, len(drop)-1)
					reps := make([]Repair, 0, len(drop)+2)
					for _, r := range batch {
						reps = append(reps, Repair{Seed: r.Seed, Coded: bytes.Clone(r.Coded)})
					}
					// Subsequent Repairs overwrites batch's backing memory; cloned reps stay valid.
					extra := blk.Repairs(300, 2)
					for _, r := range extra {
						reps = append(reps, Repair{Seed: r.Seed, Coded: bytes.Clone(r.Coded)})
					}
					s, c := blk.Repair(250)
					reps = append(reps, Repair{Seed: s, Coded: c})
					got := make(map[int][]byte, len(drop))
					if !Rebuild(have, reps, e, func(idx int, sym []byte) {
						got[idx] = bytes.Clone(sym)
					}) {
						t.Fatalf("%s, %d sources: full-rank Rebuild returned false", name, k)
					}
					if len(got) != len(drop) {
						t.Fatalf("%s, %d sources: Rebuild emitted %d sources, want %d", name, k, len(got), len(drop))
					}
					for _, idx := range drop {
						if !bytes.Equal(got[idx], orig[idx]) {
							t.Fatalf("%s, %d sources: Rebuild idx=%d mismatch", name, k, idx)
						}
					}
				}

				for i := range src {
					if !bytes.Equal(src[i], orig[i]) {
						t.Fatalf("%s, %d sources: src[%d] mutated", name, k, i)
					}
				}
			}
		}
	})
}

func BenchmarkNewBlockRepairs(b *testing.B) {
	rng := rand.New(rand.NewSource(42))
	makeSrc := func(lens []int) [][]byte {
		src := make([][]byte, len(lens))
		for i, l := range lens {
			buf := make([]byte, 1500)
			rng.Read(buf)
			src[i] = buf[:l]
		}
		return src
	}
	// Common 1-length stripe: 256 full-size packets.
	uniform1 := make([]int, 256)
	for i := range uniform1 {
		uniform1[i] = 1410
	}
	// Common 4-length stripe: exact 4 distinct lengths (zero-copy on baseline too).
	four4 := make([]int, 0, 256)
	for range 226 {
		four4 = append(four4, 1410)
	}
	for range 24 {
		four4 = append(four4, 1369)
	}
	four4 = append(four4, 1396, 1396, 1396, 1396, 1355, 1355)

	// Constructed 6-length stripe sample (256 packets, modeled on a 20%-loss bulk run).
	bulk6 := make([]int, 0, 256)
	for range 226 {
		bulk6 = append(bulk6, 1410)
	}
	for range 24 {
		bulk6 = append(bulk6, 1369)
	}
	bulk6 = append(bulk6, 1396, 1396, 1397, 1397, 1355, 1356)

	// Adversarial order: 6 rare packets (4 lengths) at front, then 226x1410 + 24x1369.
	rareFirst := append([]int{1355, 1356, 1396, 1397, 1396, 1397}, bulk6[:250]...)

	// Halves stripe: 512 half-symbols across 5 lengths.
	halves5 := make([]int, 0, 512)
	for range 418 {
		halves5 = append(halves5, 713)
	}
	for range 43 {
		halves5 = append(halves5, 692, 693)
	}
	halves5 = append(halves5, 707, 707, 707, 707, 707, 708, 708, 708)

	for _, tc := range []struct {
		name    string
		src     [][]byte
		batches int
	}{
		{"uniform256_1len_4rep", makeSrc(uniform1), 1},
		{"uniform256_1len_64rep", makeSrc(uniform1), 16},
		{"fourLens256_4rep", makeSrc(four4), 1},
		{"fourLens256_64rep", makeSrc(four4), 16},
		{"bulk256_6lens_4rep", makeSrc(bulk6), 1},
		{"bulk256_6lens_64rep", makeSrc(bulk6), 16},
		{"rareFirst256_64rep", makeSrc(rareFirst), 16},
		{"halves512_5lens_8rep", makeSrc(halves5), 2},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				blk := NewBlock(tc.src)
				for j := range tc.batches {
					_ = blk.Repairs(j*4, 4)
				}
			}
		})
	}
}
