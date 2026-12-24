// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

// TestInteractiveStreamPreemptsBulk verifies that a fresh interactive stream
// (< interactiveLimit) jumps ahead of active bulk downloads rather than waiting
// behind their queues, while preserving data integrity on every stream.
func TestInteractiveStreamPreemptsBulk(t *testing.T) {
	// Constrained bandwidth (4 Mbit/s) so bulk streams stay continuously queued.
	cl, sv, _, _ := pair(t, pathSpec{rate: 4e6 / 8, delay: 20 * time.Millisecond, queueLimit: 100 * time.Millisecond}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const numBulk = 4
	const bulkBytes = 512 << 10 // 512 KiB each -> well past interactiveLimit
	bulkData := randomBytes(bulkBytes)

	var wg sync.WaitGroup
	var bulkDone sync.WaitGroup
	bulkReady := make(chan struct{}, numBulk)
	errCh := make(chan error, numBulk+2)

	// Accept loop on server: drain bulk streams and echo interactive stream.
	go func() {
		for {
			s, err := sv.Accept(ctx)
			if err != nil {
				return
			}
			wg.Add(1)
			go func(s *Stream) {
				defer wg.Done()
				if s.Addr() == "interactive:443" {
					buf, err := io.ReadAll(s)
					if err != nil {
						errCh <- err
						return
					}
					if _, err := s.Write(buf); err != nil {
						errCh <- err
						return
					}
					_ = s.CloseWrite()
					return
				}
				// Bulk stream: notify once past interactiveLimit, then drain.
				got := 0
				signaled := false
				buf := make([]byte, 32<<10)
				for {
					n, err := s.Read(buf)
					got += n
					if !signaled && got >= interactiveLimit+16<<10 {
						signaled = true
						bulkReady <- struct{}{}
					}
					if err == io.EOF {
						break
					}
					if err != nil {
						errCh <- err
						return
					}
				}
				if got != bulkBytes {
					errCh <- io.ErrShortWrite
				}
			}(s)
		}
	}()

	for i := 0; i < numBulk; i++ {
		s, err := cl.Open("bulk:80")
		if err != nil {
			t.Fatalf("open bulk %d: %v", i, err)
		}
		bulkDone.Add(1)
		go func(s *Stream) {
			defer bulkDone.Done()
			if _, err := s.Write(bulkData); err != nil {
				errCh <- err
				return
			}
			_ = s.CloseWrite()
		}(s)
	}

	// Wait until every bulk stream has crossed interactiveLimit.
	for i := 0; i < numBulk; i++ {
		select {
		case <-bulkReady:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for bulk streams to ramp up")
		}
	}

	// Now send a small interactive request while all 4 bulk streams are actively sending.
	req := randomBytes(4 << 10)
	start := time.Now()
	is, err := cl.Open("interactive:443")
	if err != nil {
		t.Fatalf("open interactive: %v", err)
	}
	if _, err := is.Write(req); err != nil {
		t.Fatalf("write interactive: %v", err)
	}
	_ = is.CloseWrite()
	resp, err := io.ReadAll(is)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("read interactive: %v", err)
	}
	if !bytes.Equal(resp, req) {
		t.Fatalf("interactive payload mismatch: got %d B, want %d B", len(resp), len(req))
	}
	// Under 4 Mbit/s, 4 bulk streams still have >1 MB queued (~2+ seconds total).
	// Interactive echo should complete well under 1 second.
	if !underRace && took > time.Second {
		t.Fatalf("interactive stream took %v under bulk load (expected < 1s)", took)
	}

	bulkDone.Wait()
	wg.Wait()
	select {
	case err := <-errCh:
		t.Fatalf("stream error: %v", err)
	default:
	}
}

// TestBulkStreamNotStarvedByInteractiveFlood verifies that the 4:1 weighted
// priority guarantees bulk streams continue making progress even under a
// continuous stream of short interactive transfers.
func TestBulkStreamNotStarvedByInteractiveFlood(t *testing.T) {
	cl, sv, _, _ := pair(t, pathSpec{rate: 8e6 / 8, delay: 10 * time.Millisecond, queueLimit: 100 * time.Millisecond}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const bulkBytes = 256 << 10
	bulkData := randomBytes(bulkBytes)
	bulkGot := make(chan []byte, 1)
	stopFlood := make(chan struct{})

	go func() {
		for {
			s, err := sv.Accept(ctx)
			if err != nil {
				return
			}
			go func(s *Stream) {
				data, err := io.ReadAll(s)
				if err != nil {
					return
				}
				if s.Addr() == "bulk:80" {
					bulkGot <- data
					return
				}
				// Acknowledge short interactive stream completion.
				_, _ = s.Write([]byte{1})
				_ = s.CloseWrite()
			}(s)
		}
	}()

	// Open the bulk stream first and start sending so it crosses interactiveLimit.
	bs, err := cl.Open("bulk:80")
	if err != nil {
		t.Fatalf("open bulk: %v", err)
	}
	go func() {
		_, _ = bs.Write(bulkData)
		_ = bs.CloseWrite()
	}()

	// Run 4 concurrent workers continuously issuing short interactive streams
	// (< interactiveLimit each), bounded by completion so MaxStreams is respected.
	var floodWG sync.WaitGroup
	shortData := randomBytes(16 << 10)
	for w := 0; w < 4; w++ {
		floodWG.Add(1)
		go func() {
			defer floodWG.Done()
			var ack [1]byte
			for {
				select {
				case <-stopFlood:
					return
				default:
				}
				s, err := cl.Open("short:443")
				if err != nil {
					return
				}
				_, _ = s.Write(shortData)
				_ = s.CloseWrite()
				_, _ = io.ReadFull(s, ack[:])
				_ = s.Close()
			}
		}()
	}

	select {
	case got := <-bulkGot:
		close(stopFlood)
		floodWG.Wait()
		if !bytes.Equal(got, bulkData) {
			t.Fatalf("bulk data mismatch: got %d B, want %d B", len(got), len(bulkData))
		}
	case <-time.After(15 * time.Second):
		close(stopFlood)
		floodWG.Wait()
		t.Fatal("bulk stream starved under interactive flood")
	}
}
