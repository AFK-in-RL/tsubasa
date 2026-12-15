// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

// Walk up to eight outputs at a time. Each successive group of four can
// share the load and nibble extraction of every vector in the source.
// Results are allocated in small slabs so holding a repair for later
// delivery doesn't pin every other repair in the generation.
func encodeRepairs(gen uint32, first, n int, src [][]byte, size int, mixed bool) ([]RepairMeta, [][]byte) {
	stride := rowSize(size)
	metas := make([]RepairMeta, n)
	coded := make([][]byte, n)
	var streams [8]coeffStream
	batch := min(len(streams), max(1, (16<<10)/stride))
	for start := 0; start < n; start += batch {
		out := coded[start:min(start+batch, n)]
		buf := make([]byte, len(out)*stride)
		for j := range out {
			seed := repairSeed(gen, first+start+j)
			metas[start+j] = RepairMeta{Gen: gen, K: uint16(len(src)), E: uint16(size), Seed: seed, Mixed: mixed}
			streams[j] = newCoeffs(seed, mixed)
			out[j] = buf[:stride:stride]
			buf = buf[stride:]
		}
		for _, s := range src {
			j := 0
			for ; j+4 <= len(out); j += 4 {
				addMul4(out[j], out[j+1], out[j+2], out[j+3], s,
					streams[j].next(), streams[j+1].next(), streams[j+2].next(), streams[j+3].next())
			}
			for ; j < len(out); j++ {
				addMul(out[j], s, streams[j].next())
			}
		}
		for j := range out {
			out[j] = out[j][:size:size]
		}
	}
	return metas, coded
}
