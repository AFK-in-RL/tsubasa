// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"testing"
)

func TestRecvStoreReuse(t *testing.T) {
	var c Conn
	r := &c.store
	const first = 1 << 40
	r.base = first
	set := &recvSet{first: first, span: 1, k: 2}
	r.put(first, []byte{1, 2}, first, 0)
	r.put(first+2, nil, 0, 0) // rebuilt, leaving a gap at first+1
	if !r.got(first+2) || r.got(first+1) || r.held != 2 {
		t.Fatal("wrong arrival state")
	}
	if have, n := c.gather(set); n != 1 || !bytes.Equal(have[0], []byte{1, 2}) {
		t.Fatal("missing source")
	}
	c.setFree(set, first)
	c.setFree(set, first)
	r.put(first, []byte{9}, first, 0) // duplicate must not restore released bytes
	if r.held != 0 || !r.got(first) || r.data[0].b != nil {
		t.Fatal("released packet retained")
	}
	r.put(first+1, []byte{3}, first, 1)
	if len(r.data) != 1 || r.held != 1 {
		t.Fatal("entry was not reused")
	}
	if _, n := c.gather(set); n != -1 {
		t.Fatal("released member aliased a later packet")
	}
	r.advance(first+3, &c.spare)
	if r.held != 0 || len(r.slots) != 0 || !r.got(first+1) {
		t.Fatal("watermark did not release the retained packet")
	}
}

func TestRecvStoreMemberIndex(t *testing.T) {
	var c Conn
	const first = 1 << 40
	c.store.base = first
	for i := 0; i < stripeMax; i++ {
		c.store.put(first+uint64(i), []byte{1, byte(i)}, first, i)
	}
	have, n := c.gather(&recvSet{first: first, span: stripeMax - 1, k: stripeMax})
	if n != 0 {
		t.Fatalf("missing %d members", n)
	}
	for i, b := range have {
		if !bytes.Equal(b, []byte{1, byte(i)}) {
			t.Fatalf("wrong member %d", i)
		}
	}
}

// Slide a window of 8192 packet numbers in steps of 256. Leave gaps,
// record rebuilt packets and keep every eighth packet for a later repair.
func BenchmarkRecvStoreSlide(b *testing.B) {
	var r recvStore
	var spare buffers
	const step = 256
	const width = 8192
	r.base = 1
	var packets [width / 8][8]byte
	fill := func(first uint64) {
		for i := 0; i < step; i++ {
			pn := first + uint64(i)
			if i%8 == 0 {
				r.put(pn, packets[((pn-1)/8)%uint64(len(packets))][:], first, i)
			} else if i%2 == 0 || i == step-1 {
				r.put(pn, nil, 0, 0)
			}
		}
	}
	for i := 0; i < width; i += step {
		fill(1 + uint64(i))
	}
	b.ReportAllocs()
	for b.Loop() {
		r.advance(r.base+step, &spare)
		fill(r.base + width - step)
	}
}
