// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build (!darwin || ios) && !purego

package fec

func amxKernels() []kernel { return nil }

func sumAMX(dsts, srcs, coeffs [][]byte, at, n int) { panic("fec: no AMX") }
