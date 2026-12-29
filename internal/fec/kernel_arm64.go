// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build arm64 && !purego

package fec

import (
	"encoding/binary"
	"sync"
	"unsafe"

	"golang.org/x/sys/cpu"
)

//go:noescape
func mulAddEOR3(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAddNEON(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulNEON(tab *[32]byte, dst, src *byte, n int)

//go:generate go run gen_sumarm64.go

// sum1 adds the first n bytes, no fewer than 128, of up to 32 sources, each
// times its coefficient, to dst, and sum2, 64 and up, to two destinations at
// once, each with coefficients of its own. sum1NEON and sum2NEON do the same
// with base ARMv8.0-A ASIMD (no EOR3), pipelining four products at a time.
//
//go:noescape
func sum1(dst *byte, srcs *[]byte, coefs *byte, k, n int)

//go:noescape
func sum2(dst1, dst2 *byte, srcs *[]byte, coefs1, coefs2 *byte, k, n int)

//go:noescape
func sum1NEON(dst *byte, srcs *[]byte, coefs *byte, k, n int)

//go:noescape
func sum2NEON(dst1, dst2 *byte, srcs *[]byte, coefs1, coefs2 *byte, k, n int)

// Every arm64 processor has NEON, including base ASIMD byte PMULL/PMULL2 and
// PMUL. Those with the SHA-3 instructions (Apple's since the A13 and M1, Arm's
// Neoverse V1 and N2 and later) use EOR3 and Apple's fused PMULL+EOR schedule
// (sum1, sum2), and Apple's use AMX where that is faster (amx_arm64.go), on
// macOS. Processors without SHA-3 use the pipelined ARMv8.0-A PMULL kernels
// (sum1NEON, sum2NEON); only Cortex-A53 has been measured so far (other
// non-SHA-3 cores such as Neoverse N1 remain unmeasured).
var kernels = append(amxKernels(), []kernel{
	{name: "neon-pmull", block: 16, tail: true, usable: cpu.ARM64.HasSHA3, why: "no SHA-3 instructions",
		mulAdd: func(dst, src []byte, c byte) {
			mulAddEOR3(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mul: func(dst, src []byte, c byte) {
			mulNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		group: 4, one: true},
	{name: "neon", block: 16, tail: true, usable: true,
		mulAdd: func(dst, src []byte, c byte) {
			mulAddNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mul: func(dst, src []byte, c byte) {
			mulNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		group: 4, one: true},
}...)

// coeffsWide is not called: no kernel here has coeffs.
func coeffsWide(dst []byte, x uint64) { panic("fec: no kernel makes coefficients") }

// sumRoom is the sources that sumRuns adds and their coefficients, where those
// are not all.
type sumRoom struct {
	src  [][]byte
	coef [4][]byte
}

var sumPool = sync.Pool{New: func() any { return new(sumRoom) }}

// sumRuns adds every source into the destinations, no more than four, of whole
// runs of 64 bytes, each times its coefficient in the destination's row: laid
// out where l is 0, else those of length l where they are (sumBy).
func sumRuns(dsts, srcs, coeffs [][]byte, l int) {
	n, at, k := len(dsts[0]), 0, len(srcs)
	if l > 0 {
		n, at, k = l, symLenHdr, 0
		for _, s := range srcs {
			if len(s) == l {
				k++
			}
		}
	}
	if k < len(srcs) {
		room := sumPool.Get().(*sumRoom)
		defer sumPool.Put(room)
		src := room.src[:0]
		for j := range dsts {
			room.coef[j] = room.coef[j][:0]
		}
		for i, s := range srcs {
			if len(s) == l {
				src = append(src, s)
				for j := range dsts {
					room.coef[j] = append(room.coef[j], coeffs[j][i])
				}
			}
		}
		defer clear(src)
		room.src, srcs, coeffs = src, src, room.coef[:]
	}
	if l > 0 { // the first two bytes of each symbol are the same length: one product for all of them
		for j, d := range dsts {
			c := added(coeffs[j][:k])
			d[0] ^= gfMul[c][byte(l>>8)]
			d[1] ^= gfMul[c][byte(l)]
		}
	}
	if best.many != nil && len(dsts) == 3 && k >= best.from && n >= 64 {
		sumAMX(dsts, srcs, coeffs, at, n) // direct call keeps dsts/coeffs on the caller's stack
	} else {
		sumPMULL(dsts, srcs, coeffs, at, n)
	}
}

// sumPMULL adds n bytes of each source, times their coefficients, to the
// destinations from byte at on. Source chunks of at most 32 run outside
// destination pairs so 4-destination calls reuse each chunk while cache-hot.
func sumPMULL(dsts, srcs, coeffs [][]byte, at, n int) {
	s1, s2 := sum1, sum2
	if best.name == "neon" {
		s1, s2 = sum1NEON, sum2NEON
	}
	k := len(srcs)
	if pairs := len(dsts) / 2; pairs > 0 {
		const step = 64
		// Few sources, or much done twice at the end, go one by one as fast.
		if whole := (n + step - 1) &^ (step - 1); k < 5 || n < step || 3*whole > 4*n {
			for j, d := range dsts[:2*pairs] {
				for i, s := range srcs {
					addMul(d[at:at+n], s[:n], coeffs[j][i])
				}
			}
		} else {
			for i, runs := 0, (k+31)/32; runs > 0; runs-- {
				m := (k - i + runs - 1) / runs
				for p := range pairs {
					j := 2 * p
					s2(&dsts[j][at], &dsts[j+1][at], &srcs[i], &coeffs[j][i], &coeffs[j+1][i], m, n)
				}
				i += m
			}
		}
		dsts, coeffs = dsts[2*pairs:], coeffs[2*pairs:]
	}
	if len(dsts) == 0 {
		return
	}
	const step = 128
	if whole := (n + step - 1) &^ (step - 1); k < 5 || n < step || 3*whole > 4*n {
		for i, s := range srcs {
			addMul(dsts[0][at:at+n], s[:n], coeffs[0][i])
		}
		return
	}
	for i, runs := 0, (k+31)/32; runs > 0; runs-- {
		m := (k - i + runs - 1) / runs
		s1(&dsts[0][at], &srcs[i], &coeffs[0][i], m, n)
		i += m
	}
}

// added is the sum of all bytes of b.
func added(b []byte) byte {
	x := uint64(0)
	for ; len(b) >= 8; b = b[8:] {
		x ^= binary.NativeEndian.Uint64(b)
	}
	x ^= x >> 32
	x ^= x >> 16
	x ^= x >> 8
	for _, c := range b {
		x ^= uint64(c)
	}
	return byte(x)
}
