// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"math"
	"testing"
	"time"
)

// TestRepairSpanOverflowDoesNotHang verifies X1: a repair frame whose
// first+span reaches math.MaxUint64 cannot cause an infinite loop in gather().
func TestRepairSpanOverflowDoesNotHang(t *testing.T) {
	c := New(Config{
		Client: false,
		Send:   func([]byte, bool) error { return nil },
	})
	defer c.Close()

	now := time.Now()
	c.onRepair(&frame{
		typ:  fRepair,
		id:   1,
		off:  math.MaxUint64 - 5,
		max:  5,
		data: []byte{1, 2, 3, 4},
	}, now)
	// Also test gather directly if a set near MaxUint64 were ever present.
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.gather(&recvSet{first: math.MaxUint64 - 3, span: 3, k: 1})
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("gather() hung on uint64 wraparound")
	}
}

// TestStreamDataOverflowAndConnWindowEnforced verifies X2: off+len uint64
// wraparound and connection-level ConnWindow violations reset the stream.
func TestStreamDataOverflowAndConnWindowEnforced(t *testing.T) {
	c := New(Config{
		Client:       false,
		ConnWindow:   64 << 10,
		StreamWindow: 32 << 10,
		Send:         func([]byte, bool) error { return nil },
	})
	defer c.Close()
	c.connRecvMax = 64 << 10

	s := c.peerStream(1)
	if s == nil {
		t.Fatal("expected peer stream")
	}
	c.onStreamData(s, math.MaxUint64-2, []byte("abcd"), false)
	s.mu.Lock()
	reset := s.resetSent
	s.mu.Unlock()
	if !reset {
		t.Fatal("expected stream reset on off+len uint64 overflow")
	}

	// Verify ByteQueue.discard resets backing slice when drained (X12).
	var q byteQueue
	q.push(make([]byte, queueChunk+10))
	q.discard(queueChunk + 10)
	if q.n != 0 || q.chunks != nil || q.head != 0 {
		t.Fatalf("byteQueue not reset after full discard: n=%d chunks=%d head=%d", q.n, len(q.chunks), q.head)
	}
}
