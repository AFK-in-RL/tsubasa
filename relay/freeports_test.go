// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import "testing"

func TestFreePortRangeAvoidsEphemeralRange(t *testing.T) {
	first, last := freePortRange(32768, 60999)
	if first != 10000 || last != 32767 {
		t.Fatalf("freePortRange(32768, 60999) = (%d, %d), want (10000, 32767)", first, last)
	}

	first, last = freePortRange(10240, 65535)
	if last >= 10240 || last-first+1 < freeSpare {
		t.Fatalf("freePortRange(10240, 65535) = (%d, %d), want non-overlapping range with >=%d ports", first, last, freeSpare)
	}

	first, last = freePortRange(10000, 65535)
	if first < 1024 || last >= 10000 || last-first+1 < freeSpare {
		t.Fatalf("freePortRange(10000, 65535) = (%d, %d), want non-overlapping range in [1024, 9999] with >=%d ports", first, last, freeSpare)
	}

	first, last = freePortRange(1024, 65535)
	if first != freeFirst || last != freeLast {
		t.Fatalf("freePortRange(1024, 65535) = (%d, %d), want fallback (%d, %d)", first, last, freeFirst, freeLast)
	}
}
