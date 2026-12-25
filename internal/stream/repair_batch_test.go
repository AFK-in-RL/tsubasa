// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/internal/fec"
)

// A queued packet must not alias a batch reused before SendBatch runs.
func TestRepairBatchQueued(t *testing.T) {
	for _, short := range []bool{false, true} {
		c := newConn(Config{Reads312: func() bool { return short }, SendBatch: func(uint8, [][]byte, []bool) error { return nil }})
		now := time.Now()
		c.pn = 2
		s := &stripe{first: 1, k: 1, uncut: true, block: fec.NewBlock([][]byte{bytes.Repeat([]byte{7}, 500)})}
		c.owing = s
		if sent, _ := c.sendPacket(now, 1300, true); !sent || len(c.out.pkts) != 1 || c.spareRepair == nil {
			t.Fatal("first repair not queued")
		}
		saved := bytes.Clone(c.out.pkts[0])
		batch := c.spareRepair
		s.block = fec.NewBlock([][]byte{bytes.Repeat([]byte{9}, 400)})
		if sent, _ := c.sendPacket(now, 1300, true); !sent || c.spareRepair != batch || !bytes.Equal(saved, c.out.pkts[0]) {
			t.Fatal("batch not reused or queued packet changed")
		}
		c.ackNow, c.arr.top, c.arr.topAt = true, 1, now
		if sent, numbered := c.sendPacket(now, 400, true); !sent || numbered || c.spareRepair != batch || s.batch != nil || s.ready != nil {
			t.Fatal("report did not release displaced repair")
		}
	}
}

func TestPendingRepairBatches(t *testing.T) {
	c := newConn(Config{})
	a, b := &stripe{}, &stripe{}
	for _, s := range []*stripe{a, b} {
		s.uncut = true
		s.block = fec.NewBlock([][]byte{{1, 2, 3}})
		s.batch = new(fec.RepairBatch)
		s.ready = s.batch.Fill(s.block, 0, 2)
	}
	want := bytes.Clone(a.ready[1].Coded)
	c.stripeRepair(a)
	c.stripeRepair(b)
	c.halve(b)
	if b.ready != nil || b.batch != nil || !bytes.Equal(a.ready[0].Coded, want) {
		t.Fatal("halving disturbed a pending batch")
	}
	c.live = 1
	c.stripeDone(a)
	if a.ready != nil || a.batch != nil {
		t.Fatal("completed stripe retained its batch")
	}
}
