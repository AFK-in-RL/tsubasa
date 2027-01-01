// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/internal/cc"
)

func TestQueueWindowUpdatesCallsMaxPacketOnce(t *testing.T) {
	var calls atomic.Int64
	const mp = 1300
	c := newConn(Config{
		Send: func(uint8, []byte, bool) error { return nil },
		MaxPacket: func() int {
			calls.Add(1)
			return mp
		},
	})
	now := time.Now()
	for i := range uint64(64) {
		c.peerStream(2*i + 1)
	}
	c.queueWindowUpdates(now)
	calls.Store(0)
	c.queueWindowUpdates(now.Add(10 * time.Second))
	if got := calls.Load(); got != 1 {
		t.Fatalf("queueWindowUpdates called MaxPacket %d times for 64 streams, want 1", got)
	}
	s := c.all[0]
	s.mu.Lock()
	got := s.window(c.windowFloor(), true)
	calls.Store(0)
	_ = s.tellDue(0, false)
	readCalls := calls.Load()
	s.mu.Unlock()
	if want := uint64(cc.FirstWindow * mp); got != want {
		t.Fatalf("idle stream window = %d, want %d", got, want)
	}
	if readCalls != 1 {
		t.Fatalf("tellDue(0, false) called MaxPacket %d times, want 1", readCalls)
	}
}
