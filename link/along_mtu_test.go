// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"bytes"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/fec"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func newAlongMTUTestPair(t *testing.T, maxWire int) (sender, receiver *Link) {
	t.Helper()
	psk := crypto.DerivePSK("along-mtu-test-key-0123456789abcdef012345")
	caps := (crypto.Capabilities &^ crypto.CapPQ) | crypto.CapAlong
	init, err := crypto.NewInitiator(psk)
	if err != nil {
		t.Fatal(err)
	}
	init.Announce(caps)
	resp := crypto.NewResponder(psk)
	resp.Announce(caps)
	hello, err := init.Hello()
	if err != nil {
		t.Fatal(err)
	}
	rwire, srvSess, err := resp.Accept(hello)
	if err != nil {
		t.Fatal(err)
	}
	cliSess, err := init.Finish(rwire)
	if err != nil {
		t.Fatal(err)
	}
	sender, err = New(cliSess, sizing.Window{}, maxWire, sizing.Auto)
	if err != nil {
		t.Fatal(err)
	}
	receiver, err = New(srvSess, sizing.Window{}, maxWire, sizing.Auto)
	if err != nil {
		t.Fatal(err)
	}
	sender.EnableFEC(16, 1)
	receiver.EnableFEC(16, 1)
	return sender, receiver
}

func TestRepairAlongDropNoAccounting(t *testing.T) {
	s, _ := newAlongMTUTestPair(t, 1400)
	now := time.Unix(1_700_000_000, 0)
	big := make([]byte, 1200)
	s.mu.Lock()
	for i := range 8 {
		s.along.sent.Add(big, now.Add(time.Duration(i)*time.Millisecond))
	}
	// Emit one repair at the initial 1400 B MTU before shrinking.
	if w := s.repairAlong(7, 8, 0.2, alongReads, now.Add(8*time.Millisecond)); len(w) != 1 {
		s.mu.Unlock()
		t.Fatalf("pre-shrink repairAlong emitted %d packets, want 1", len(w))
	}
	beforeMade := s.nRepairsMade.Load()
	beforeRepairs := len(s.along.repairs)
	s.mu.Unlock()

	// Shrink MTU below the kept 1200 B packets and call repairAlong directly.
	s.Fits(1150)

	s.mu.Lock()
	got := s.repairAlong(7, 8, 0.2, alongReads, now.Add(9*time.Millisecond))
	afterRepairs := len(s.along.repairs)
	s.mu.Unlock()
	afterMade := s.nRepairsMade.Load()

	if got != nil {
		t.Fatalf("post-shrink repairAlong of 1200 B packets returned %d bytes, want nil", len(got[0]))
	}
	if afterMade != beforeMade {
		t.Errorf("nRepairsMade incremented on dropped repair: %d -> %d", beforeMade, afterMade)
	}
	if afterRepairs != beforeRepairs {
		t.Errorf("a.repairs appended on dropped repair: %d -> %d", beforeRepairs, afterRepairs)
	}
}

func TestAnswerAlongOversizedNoTokenBurn(t *testing.T) {
	loss := 0.1 // default lone() with no path samples
	wantFit := int(8 + fec.Enough(loss, 1, 8, 0.05))
	for _, tc := range []struct {
		name    string
		balance float64
	}{
		{"above_oversized_cost", 24},
		{"below_oversized_cost", float64(wantFit)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newAlongMTUTestPair(t, 1400)
			now := time.Unix(1_700_000_000, 0)
			big := make([]byte, 1200)
			small := make([]byte, 600)
			s.mu.Lock()
			// Sources 0..15 oversized (> 1150 B), 16..23 fitting, 24 subsequent arrival.
			for i := range 16 {
				s.along.sent.Add(big, now.Add(time.Duration(i)*time.Millisecond))
			}
			for i := 16; i < 25; i++ {
				s.along.sent.Add(small, now.Add(time.Duration(i)*time.Millisecond))
			}
			s.harqTokens = tc.balance
			s.mu.Unlock()

			s.Fits(1150)

			oversized := frame.NackEntry{Gen: (1 << 16) | uint32(uint16(15)), Have: 16, Try: 16}
			fitting := frame.NackEntry{Gen: (2 << 16) | uint32(uint16(23)), Have: 8, Try: 8}
			out := s.AnswerNack([]frame.NackEntry{oversized, fitting})
			if len(out) != wantFit {
				t.Fatalf("emitted %d replies, want %d (balance=%v)", len(out), wantFit, tc.balance)
			}
			for i, w := range out {
				if len(w) > 1150 {
					t.Fatalf("reply %d len=%d > 1150", i, len(w))
				}
			}
			s.mu.Lock()
			left, answered := s.harqTokens, s.along.answered
			s.mu.Unlock()
			if wantLeft := tc.balance - float64(wantFit); left != wantLeft {
				t.Fatalf("harqTokens = %v, want %v (oversized lot burned tokens)", left, wantLeft)
			}
			if answered != 2 {
				t.Fatalf("answered = %d, want 2", answered)
			}
		})
	}
}

func TestAlongMTUDropNoOversizedRepair(t *testing.T) {
	s, r := newAlongMTUTestPair(t, 1400)

	// Send pre-drop 1200 B packets that stay inside Sent.ring across the MTU shrink.
	big := make([]byte, 1200)
	for i := range 24 {
		big[0] = byte(i)
		ws, err := s.Encode(big)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ws {
			if _, err := r.Decode(w); err != nil {
				t.Fatal(err)
			}
		}
	}

	const newMTU = 1150
	s.Fits(newMTU)

	// Drop the first post-drop 700 B source on the wire and verify post-drop repairs stay <= newMTU
	// and still allow an unmodified receiver to reconstruct it.
	post0 := bytes.Repeat([]byte{0x5a}, 700)
	var recovered bool
	var postWires [][]byte
	for i := range 16 {
		p := bytes.Repeat([]byte{byte(0x60 + i)}, 700)
		if i == 0 {
			p = post0
		}
		ws, err := s.Encode(p)
		if err != nil {
			t.Fatal(err)
		}
		for j, w := range ws {
			if len(w) > newMTU {
				t.Fatalf("post-drop Encode packet %d[%d] len=%d > %d", i, j, len(w), newMTU)
			}
			if i == 0 && j == 0 {
				continue // drop post0 source packet
			}
			postWires = append(postWires, w)
		}
	}
	s.mu.Lock()
	lastAt, wait := s.along.last, s.along.wait()
	s.mu.Unlock()
	flushed := s.flushAlong(lastAt.Add(wait), new(due))
	if len(flushed) == 0 {
		t.Fatal("flushAlong emitted no repairs after wait()")
	}
	for _, w := range flushed {
		if len(w) > newMTU {
			t.Fatalf("post-drop flushAlong repair len=%d > %d", len(w), newMTU)
		}
		postWires = append(postWires, w)
	}
	for _, w := range postWires {
		evs, err := r.Decode(w)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			if ev.Type == EventData && bytes.Equal(ev.Data, post0) {
				recovered = true
			}
		}
	}
	if !recovered {
		t.Fatal("receiver did not recover dropped post-drop source from shrunk-MTU repairs")
	}
}
