// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package link

import (
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/internal/fec"
	"github.com/AFK-in-RL/tsubasa/internal/frame"
	"github.com/AFK-in-RL/tsubasa/sizing"
)

func newAlongTestPair(t *testing.T, maxWire int) (sender, receiver *Link) {
	t.Helper()
	psk := crypto.DerivePSK("along-test-key-material-0123456789abcdef")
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

func TestAnswerAlongEvictedNoTokenBurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		balance float64 // <=0 uses exact wantKept (below evicted lot's cost)
	}{
		{"above_evicted_cost", 24},
		{"below_evicted_cost", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newAlongTestPair(t, 1400)
			now := time.Now()
			payload := make([]byte, 128)
			for i := range 5000 {
				s.along.sent.Add(payload, now.Add(time.Duration(i)*10*time.Microsecond))
			}
			loss := s.weather().lone()
			wantKept := int(8 + fec.Enough(loss, 1, 8, 0.05))
			balance := tc.balance
			if balance <= 0 {
				balance = float64(wantKept)
			}

			s.mu.Lock()
			s.harqTokens = balance
			s.mu.Unlock()

			evicted := frame.NackEntry{Gen: (1 << 16) | uint32(uint16(100)), Have: 16, Try: 16}
			kept := frame.NackEntry{Gen: (2 << 16) | uint32(uint16(4950)), Have: 8, Try: 8}

			out := s.AnswerNack([]frame.NackEntry{evicted, kept})
			if len(out) != wantKept {
				t.Fatalf("emitted %d replies, want %d (balance=%v)", len(out), wantKept, balance)
			}
			s.mu.Lock()
			left, answered := s.harqTokens, s.along.answered
			s.mu.Unlock()
			if wantLeft := balance - float64(wantKept); left != wantLeft {
				t.Fatalf("harqTokens = %v, want %v", left, wantLeft)
			}
			if answered != 2 {
				t.Fatalf("answered = %d, want 2", answered)
			}
		})
	}
}

func TestAnswerAlongNoAnsweredLeapfrog(t *testing.T) {
	s, _ := newAlongTestPair(t, 1400)
	now := time.Now()
	payload := make([]byte, 128)
	for i := range 100 {
		s.along.sent.Add(payload, now.Add(time.Duration(i)*time.Millisecond))
	}
	loss := s.weather().lone()
	wantLot1 := int(8 + fec.Enough(loss, 1, 8, 0.05))
	wantLot2 := int(2 + fec.Enough(loss, 1, 2, 0.05))

	s.mu.Lock()
	s.harqTokens = float64(wantLot2) // enough for lot2, not for lot1
	s.mu.Unlock()

	lot1 := frame.NackEntry{Gen: (1 << 16) | uint32(uint16(60)), Have: 8, Try: 8}
	lot2 := frame.NackEntry{Gen: (2 << 16) | uint32(uint16(90)), Have: 2, Try: 2}

	out := s.AnswerNack([]frame.NackEntry{lot1, lot2})
	s.mu.Lock()
	answered := s.along.answered
	s.mu.Unlock()
	if len(out) != 0 || answered != 0 {
		t.Fatalf("starved lot1 allowed later lot2 to emit %d replies with answered=%d", len(out), answered)
	}

	s.mu.Lock()
	s.harqTokens = 32
	s.mu.Unlock()
	out = s.AnswerNack([]frame.NackEntry{lot1, lot2})
	if len(out) != wantLot1+wantLot2 {
		t.Fatalf("duplicate NACK after refill emitted %d replies, want %d", len(out), wantLot1+wantLot2)
	}
	s.mu.Lock()
	answered = s.along.answered
	s.mu.Unlock()
	if answered != 2 {
		t.Fatalf("answered = %d after refill, want 2", answered)
	}
}

func TestAnswerAlongDoesNotSwallowFlush(t *testing.T) {
	s, r := newAlongTestPair(t, 1400)
	now := time.Now()

	p0 := s.paths[0]
	p0.fates.mu.Lock()
	p0.fates.all = tally{n: 2000, lost: 16, off: 0} // ~1.2% Wilson upper, clump=1 -> Enough(loss,1,1,0.002)==1
	p0.fates.at = now
	p0.fates.mu.Unlock()
	if w := s.weather(); fec.Enough(w.loss, w.clump, 1, alongSoonMiss) != 1 {
		t.Fatalf("precondition failed: weather=%+v Enough=%v, want 1", w, fec.Enough(w.loss, w.clump, 1, alongSoonMiss))
	}

	oldT := now.Add(-30 * time.Millisecond)
	payload := make([]byte, 200)
	s.mu.Lock()
	for i := range 32 {
		p := frame.AppendDataShort(make([]byte, frame.SourceHdr, frame.SourceHdr+frame.DataShort+len(payload)), payload, uint32(i))
		n := s.along.sent.Add(p[frame.SourceHdr:], oldT.Add(time.Duration(i)*100*time.Microsecond))
		frame.PutSource(p, uint32(n))
	}
	s.along.run, s.along.sized, s.along.sizedFor = 64, oldT, 64
	s.along.last, s.along.gap = oldT.Add(3100*time.Microsecond), alongLater
	s.along.credit, s.along.repairs = 0, nil
	s.along.open, s.along.later = false, false
	s.harqTokens = 32
	s.mu.Unlock()

	wires, err := s.Encode(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(wires) != 1 {
		t.Fatalf("expected 0 immediate repairs on N, got %d wires", len(wires))
	}
	s.mu.Lock()
	seqN := s.along.sent.Next() - 1
	s.along.last = now
	s.mu.Unlock()

	// Answer an old-burst NACK strictly between encoding N and the 2ms quiet-end flush.
	oldLot := frame.NackEntry{Gen: (1 << 16) | uint32(uint16(5)), Have: 1, Try: 1}
	if ans := s.AnswerNack([]frame.NackEntry{oldLot}); len(ans) == 0 {
		t.Fatal("expected old-burst NACK reply")
	}

	s.mu.Lock()
	if len(s.along.repairs) != 0 {
		t.Fatalf("answerAlong polluted a.repairs = %+v, want empty", s.along.repairs)
	}
	s.mu.Unlock()

	flushed := s.flushAlong(now.Add(alongQuiet+100*time.Microsecond), new(due))
	if len(flushed) != 1 {
		t.Fatalf("flushAlong emitted %d repairs, want 1 (swallowed by answerAlong)", len(flushed))
	}
	pl, _, err := r.sess.OpenPacket(flushed[0])
	if err != nil {
		t.Fatal(err)
	}
	pl, _, _, err = frame.Split(pl)
	if err != nil {
		t.Fatal(err)
	}
	f, err := frame.Parse(pl)
	if err != nil {
		t.Fatal(err)
	}
	if f.Type != frame.TypeRepair || uint64(f.Num) != seqN {
		t.Fatalf("flush repair = (type=%v num=%d), want TypeRepair num=%d", f.Type, f.Num, seqN)
	}

	// Another old-burst NACK reply must not append to a.repairs either.
	if ans := s.AnswerNack([]frame.NackEntry{{Gen: (2 << 16) | uint32(uint16(6)), Have: 1, Try: 1}}); len(ans) == 0 {
		t.Fatal("expected second old-burst NACK reply")
	}
	s.mu.Lock()
	if len(s.along.repairs) != 1 || s.along.repairs[0].n != seqN+1 {
		t.Fatalf("a.repairs = %+v, want single proactive entry n=%d", s.along.repairs, seqN+1)
	}
	s.mu.Unlock()
}
