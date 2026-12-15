// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package fec is tsubasa's forward-error-correction core: a generation-based
// random linear code over GF(256). Source datagrams are sent verbatim
// (systematic -- zero decode cost when nothing is lost); a tunable number of
// repair symbols per generation lets the receiver reconstruct losses, including
// bursts, without a retransmit round trip. This is the loss-resilience half of
// "a good experience even on a bad line"; the redundancy ratio is meant to be
// driven by the measured loss rate.
//
// GF(256) uses the primitive polynomial 0x11D (x^8+x^4+x^3+x^2+1), the same
// field as Reed-Solomon. Scalar and vector products use the same field tables.
package fec

var (
	products = multiplicationTable() // one lookup per byte in a scalar multiply-add
	inverse  [256]byte
	nibbles  [256][32]byte // products of the low and high nibbles, respectively
)

func multiplicationTable() (table [256][256]byte) {
	// Multiplication by c is linear over GF(2). Extend a row by one
	// input bit at a time, reducing each successive power of x modulo 0x11D.
	for c := range table {
		row := &table[c]
		x := c
		for bit := 1; bit < 256; bit <<= 1 {
			for i := 0; i < bit; i++ {
				row[bit+i] = row[i] ^ byte(x)
			}
			x <<= 1
			if x&0x100 != 0 {
				x ^= 0x11D
			}
		}
	}
	return table
}

func init() {
	for c := range products {
		row := &products[c]
		for i, v := range row {
			if v == 1 {
				inverse[c] = byte(i)
				break
			}
		}
		for i := 0; i < 16; i++ {
			nibbles[c][i] = row[i]
			nibbles[c][16+i] = row[i<<4]
		}
	}
}

func gmul(a, b byte) byte { return products[a][b] }

// ginv returns 1/a in GF(256); a must be non-zero.
func ginv(a byte) byte { return inverse[a] }

// addMul XORs c*src into dst. A short source is implicitly zero-extended.
// The slices may be identical (scale), so no two blocks may overlap.
func addMul(dst, src []byte, c byte) {
	if c == 0 {
		return
	}
	dst = dst[:len(src)]
	if n := len(src) &^ 15; n != 0 && addMulBlocks(&dst[0], &src[0], n, c) {
		src = src[n:]
		dst = dst[n:]
	}
	row := &products[c]
	for i, v := range src {
		dst[i] ^= row[v]
	}
}

// addMul4 updates four distinct rows from one source. All rows, including
// the source, are disjoint. Check lengths in Go before entering assembly.
func addMul4(d0, d1, d2, d3, src []byte, a, b, c, d byte) {
	n := len(src)
	if n >= 128 && n&63 == 0 && n <= len(d0) && n <= len(d1) && n <= len(d2) && n <= len(d3) &&
		addMul4Blocks(&d0[0], &d1[0], &d2[0], &d3[0], &src[0], n, a, b, c, d) {
		return
	}
	addMul(d0, src, a)
	addMul(d1, src, b)
	addMul(d2, src, c)
	addMul(d3, src, d)
}

// scale does v[i] *= c in place. x + (c+1)*x = c*x in characteristic two.
func scale(v []byte, c byte) {
	switch c {
	case 0:
		clear(v)
	case 1:
		return
	default:
		addMul(v, v, c^1)
	}
}

// Both ends walk the same coefficient sequence, one non-zero coefficient per
// source. The encoder can consume it directly without allocating a row.
type coeffStream struct {
	state uint64
	buf   uint64
	left  uint8
	mixed bool
}

func newCoeffs(seed uint32, mixed bool) coeffStream {
	if mixed {
		return coeffStream{state: uint64(seed) * 0x9e3779b97f4a7c15, mixed: true}
	}
	return coeffStream{state: uint64(seed)<<1 | 1}
}

func (s *coeffStream) next() byte {
	if s.mixed {
		if s.left == 0 {
			s.state += 0x9e3779b97f4a7c15
			z := s.state
			z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
			z = (z ^ z>>27) * 0x94d049bb133111eb
			z ^= z >> 31
			s.buf = z
			s.left = 8
		}
		c := byte(s.buf)
		s.buf >>= 8
		s.left--
		if c == 0 {
			return 1
		}
		return c
	}
	x := s.state
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	s.state = x
	if byte(x) == 0 {
		return 1
	}
	return byte(x)
}

func fillCoeffsFor(seed uint32, mixed bool, dst []byte) {
	s := newCoeffs(seed, mixed)
	for i := range dst {
		dst[i] = s.next()
	}
}

// genCoeffs deterministically derives n non-zero GF(256) coefficients from a
// seed. Encoder and decoder call this with the same (seed, n), so repair
// coefficients need not be transmitted.
//
// xorshift is linear over GF(2): the coefficients of seeds a^b are those of a
// plus those of b, byte by byte -- which is addition in GF(256). Repairs whose
// seeds are dependent over GF(2) are dependent equations, and no more than 33
// seeds can be independent: a generation that needs more repairs than that
// never decodes, and one that needs a score of them decodes only if its seeds
// happen to be independent. Seeds spread by a hash (repairSeed) make the
// latter likely; genCoeffsMixed, which peers must agree to use, removes the
// limit.
func genCoeffs(seed uint32, n int) []byte {
	out := make([]byte, n)
	fillCoeffsFor(seed, false, out)
	return out
}

// genCoeffsMixed derives n non-zero coefficients through splitmix64, whose
// multiplications make them no linear function of the seed: repairs behave as
// random equations, as many as a generation needs.
func genCoeffsMixed(seed uint32, n int) []byte {
	out := make([]byte, n)
	fillCoeffsFor(seed, true, out)
	return out
}

// coeffsFor is the coefficient row of a repair under either scheme.
func coeffsFor(seed uint32, n int, mixed bool) []byte {
	out := make([]byte, n)
	fillCoeffsFor(seed, mixed, out)
	return out
}
