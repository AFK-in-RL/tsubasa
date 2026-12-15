// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

// Independent shift-and-reduce product, including the 0x11D reduction bit.
func polynomialProduct(a, b byte) byte {
	var p byte
	for b != 0 {
		if b&1 != 0 {
			p ^= a
		}
		carry := a&0x80 != 0
		a <<= 1
		if carry {
			a ^= 0x1d
		}
		b >>= 1
	}
	return p
}

func TestGFVectorEdges(t *testing.T) {
	src := make([]byte, MaxSymE+1)[1:]
	for i := range src {
		src[i] = byte(i)
	}
	for _, n := range []int{0, 1, 2, 15, 16, 17, 31, 32, 33, 47, 48, 63, 64, 65, 127, 128, 129, 1201, 1300, MaxSymE} {
		dst := bytes.Repeat([]byte{0xa5}, n+4)
		addMul(dst[3:], src[:n], 0x93)
		for i, v := range dst {
			want := byte(0xa5)
			if i >= 3 && i < n+3 {
				want ^= polynomialProduct(src[i-3], 0x93)
			}
			if v != want {
				t.Fatalf("addMul length %d at %d: got %x, want %x", n, i, v, want)
			}
		}
	}
	var scaled [257]byte
	for c := 0; c < 256; c++ {
		copy(scaled[:], src)
		scale(scaled[:], byte(c))
		for i, v := range scaled {
			if want := polynomialProduct(byte(i), byte(c)); v != want || gmul(byte(i), byte(c)) != want {
				t.Fatalf("scale or scalar product wrong at %d * %d", i, c)
			}
		}
	}
}

// Fixed wire vectors catch changes shared by the encoder and decoder. Cross
// a batch boundary and continue the same sequence through HARQ, for both
// xorshift and mixed coefficient schemes.
func TestRepairWireVectors(t *testing.T) {
	const gen = 0xdeadbeef
	cases := []struct {
		mixed bool
		want  []struct {
			r    int
			seed uint32
			hex  string
		}
	}{
		{
			mixed: false,
			want: []struct {
				r    int
				seed uint32
				hex  string
			}{
				{0, 0x87d0e287, "002937169dc4e6519522d166a215378044f3bf"},
				{1, 0x658aa236, "00efb163d0fdba1ae74769c93494d3738e2ed2"},
				{8, 0x0a71f754, "0092f0cf9924706c4854e0fcd8c4908ca8b4dd"},
				{9, 0x680ad6e2, "00dae03ae32860785048c0d8f0e8a0b890889d"},
			},
		},
		{
			mixed: true,
			want: []struct {
				r    int
				seed uint32
				hex  string
			}{
				{0, 0x87d0e287, "00837c3ee610cb3020db8b70609b40bbab500b"},
				{1, 0x658aa236, "00656838fe4a13de945926eba16c35f8b27f4c"},
				{8, 0x0a71f754, "00a391a30aa16afe5fcbd440e175be2a8b1fb5"},
				{9, 0x680ad6e2, "00334d21dc217c63425df8e7c6d9849bbaa5ed"},
			},
		},
	}
	for _, group := range cases {
		enc := NewEncoder()
		enc.Mixed = group.mixed
		enc.SetRetention(1, 0, 0)
		enc.gen = gen
		for _, src := range [][]byte{nil, []byte("abc"), {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, {0xff, 0}} {
			enc.AddSource(src)
			clear(src)
		}
		metas, coded := enc.Seal(1)
		more, repairs := enc.MoreRepairs(gen, 9)
		metas, coded = append(metas, more...), append(coded, repairs...)
		for _, tc := range group.want {
			want := RepairMeta{Gen: gen, K: 4, E: 19, Seed: tc.seed, Mixed: group.mixed}
			if metas[tc.r] != want || hex.EncodeToString(coded[tc.r]) != tc.hex {
				t.Fatalf("mixed=%v repair %d: got %+v %x, want %+v %s",
					group.mixed, tc.r, metas[tc.r], coded[tc.r], want, tc.hex)
			}
		}
		for _, c := range coded {
			if cap(c) != len(c) {
				t.Fatal("append could overwrite another repair")
			}
		}
	}
}

// Verify coeffStream(mixed=true) matches the reference splitmix64 byte-for-byte
// across 8-byte block boundaries and edge lengths.
func TestMixedCoeffStreamMatchesReference(t *testing.T) {
	refMixed := func(seed uint32, n int) []byte {
		x := uint64(seed) * 0x9e3779b97f4a7c15
		out := make([]byte, n)
		for i := 0; i < n; i += 8 {
			x += 0x9e3779b97f4a7c15
			z := x
			z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
			z = (z ^ z>>27) * 0x94d049bb133111eb
			z ^= z >> 31
			for j := 0; j < 8 && i+j < n; j++ {
				c := byte(z >> (8 * j))
				if c == 0 {
					c = 1
				}
				out[i+j] = c
			}
		}
		return out
	}
	for _, seed := range []uint32{0, 1, 0x87d0e287, 0xffffffff} {
		for _, n := range []int{0, 1, 7, 8, 9, 15, 16, 17, 64, 100, 256} {
			got := coeffsFor(seed, n, true)
			want := refMixed(seed, n)
			if !bytes.Equal(got, want) {
				t.Fatalf("seed=0x%x n=%d: coeffStream mismatch", seed, n)
			}
		}
	}
}

// Seeds 1 and 226 yield proportional rows for k=2. The third packet must
// pivot past the dependent row and solve using the unmodified first one.
func TestDependentRepairRetry(t *testing.T) {
	dec := NewDecoder(1)
	add := func(seed uint32, coded []byte) []Recovered {
		out := dec.AddRepair(RepairMeta{K: 2, E: 5, Seed: seed}, coded)
		clear(coded)
		return out
	}
	if add(1, []byte{0, 3, 214, 78, 162}) != nil || add(226, []byte{0, 99, 9, 123, 91}) != nil {
		t.Fatal("dependent repairs solved early")
	}
	out := add(2, []byte{0, 6, 17, 157, 70})
	if len(out) != 2 || string(out[0].Payload) != "one" || string(out[1].Payload) != "two" {
		t.Fatalf("retry after dependent repairs: %+v", out)
	}
}

func TestBulkHighLoss(t *testing.T) {
	const k = 32
	for _, mixed := range []bool{false, true} {
		enc, dec := NewEncoder(), NewDecoder(1)
		enc.Mixed = mixed
		enc.SetRetention(1, 0, 0)
		var src [k][]byte
		for i := range src {
			src[i] = bytes.Repeat([]byte{byte(i + 1)}, 1200+i*3)
			enc.AddSource(src[i])
		}
		metas, coded := enc.Seal(k + 8)
		if len(metas) != k+8 || len(coded) != k+8 {
			t.Fatalf("mixed=%v: Seal truncated initial repair batch: got %d", mixed, len(metas))
		}
		if more, _ := enc.MoreRepairs(0, 1); more != nil {
			t.Fatalf("mixed=%v: HARQ exceeded cumulative k+8 cap", mixed)
		}
		// Receive 10 of 32 sources and 22 distinct repairs out of 40.
		// With 21 repairs and 10 sources the system is underdetermined;
		// a duplicate repair (metas[15]) must not solve it, and the 22nd
		// distinct repair reaches full rank 22.
		var seen [k]bool
		check := func(out []Recovered) {
			for _, rec := range out {
				if seen[rec.Idx] || !bytes.Equal(rec.Payload, src[rec.Idx]) || rec.Reconstructed != (rec.Idx >= 10) {
					t.Fatalf("mixed=%v: wrong or duplicate source %d", mixed, rec.Idx)
				}
				seen[rec.Idx] = true
			}
		}
		for i := 0; i < 9; i++ {
			check(dec.AddSource(0, i, src[i]))
		}
		for i := 0; i < 21; i++ {
			r := (i * 13) % len(metas)
			check(dec.AddRepair(metas[r], coded[r]))
		}
		last := dec.AddSource(0, 9, src[9])
		dupIdx := (15 * 13) % len(metas)
		if len(last) != 1 || last[0].Idx != 9 || dec.AddRepair(metas[dupIdx], coded[dupIdx]) != nil {
			t.Fatalf("mixed=%v: deficient system or duplicate repair produced data", mixed)
		}
		check(last)
		rLast := (21 * 13) % len(metas)
		check(dec.AddRepair(metas[rLast], coded[rLast]))
		for i, ok := range seen {
			if !ok {
				t.Fatalf("mixed=%v: missing source %d", mixed, i)
			}
		}
	}
}

func TestReusedSymbolsAndLateSources(t *testing.T) {
	enc, dec := NewEncoder(), NewDecoder(1)
	enc.SetRetention(1, 0, 0)
	var held []byte
	for g, k := range []int{3, 32, 8, 1, 65, MaxGenK} {
		var lost []byte
		for i := 0; i < k; i++ {
			payload := bytes.Repeat([]byte{byte(i), byte(g)}, 9)
			if k == 1 {
				payload = nil
			}
			gen, idx := enc.AddSource(payload)
			if i == k-1 {
				lost = payload
				continue
			}
			out := dec.AddSource(gen, idx, payload)
			clear(payload)
			clear(out[0].Payload)
		}
		metas, coded := enc.Seal(1)
		out := dec.AddRepair(metas[0], coded[0])
		clear(coded[0])
		if len(out) != 1 || out[0].Idx != k-1 || !out[0].Reconstructed || !bytes.Equal(out[0].Payload, lost) {
			t.Fatalf("generation %d: wrong recovery %+v", g, out)
		}
		if g == 0 {
			held = out[0].Payload
		}
		if dec.AddSource(uint32(g), k-1, lost) != nil {
			t.Fatal("late original delivered twice")
		}
	}
	if !bytes.Equal(held, bytes.Repeat([]byte{2, 0}, 9)) {
		t.Fatal("a subsequent solve overwrote previously delivered data")
	}
}

func TestUnsolvedRowsRecycledOnRetirement(t *testing.T) {
	dec := NewDecoder(1)
	payload := bytes.Repeat([]byte{0x23}, 1250)
	owned := dec.AddSource(0, 0, payload)
	dec.AddRepair(RepairMeta{Gen: 0, K: 4, E: 1252, Seed: 1}, make([]byte, 1252))
	dec.AddSource(1, 0, bytes.Repeat([]byte{0x55}, len(payload)))
	if len(dec.free) != 1 {
		t.Fatalf("retired two rows and consumed one, got %d free", len(dec.free))
	}
	dec.AddSource(1, 1, bytes.Repeat([]byte{0x66}, len(payload)))
	if len(dec.free) != 0 {
		t.Fatal("second source did not consume the remaining row")
	}
	if !bytes.Equal(owned[0].Payload, payload) {
		t.Fatal("reused rows changed a previously delivered source")
	}
	if dec.AddSource(0, 0, payload) != nil || len(dec.AddSource(0, 1, payload)) != 1 {
		t.Fatal("retirement lost the set of delivered indices")
	}
}

func TestInternalPaddingIsNotData(t *testing.T) {
	// The claimed payload fits the rounded buffer but exceeds the wire E.
	m := RepairMeta{K: 1, E: 129, Seed: 1}
	coded := make([]byte, m.E)
	binary.BigEndian.PutUint16(coded, 128)
	scale(coded, genCoeffs(m.Seed, 1)[0])
	if out := NewDecoder(1).AddRepair(m, coded); out != nil {
		t.Fatal("decoder accepted a payload extending into internal padding")
	}
}
