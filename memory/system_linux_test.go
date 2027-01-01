// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package memory

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledMemAvailableZero(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/meminfo", "MemTotal:        4194304 kB\nMemAvailable:          0 kB\n")
	writeFile(t, root, "proc/self/cgroup", "0::/\n")

	left, most := installed(root)
	if most != 4<<30 || left == nil {
		t.Fatalf("installed() = (%v, %d), want non-nil and %d", left != nil, most, int64(4<<30))
	}
	if got := left(); got != 0 {
		t.Fatalf("left() = %d, want 0 when MemAvailable is 0 kB", got)
	}
}

func TestTakeBackpressureAfterMemAvailableZero(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/meminfo", "MemTotal:        4194304 kB\nMemAvailable:          0 kB\n")
	writeFile(t, root, "proc/self/cgroup", "0::/\n")

	left, _ := installed(root)
	if left == nil {
		t.Fatal("left = nil, want non-nil")
	}
	t.Cleanup(func() { From(nil, 0) })
	From(left, 64<<20)

	// A single MemAvailable: 0 kB reading must refuse Take and must not store ~2.3e18 credit.
	if Take(1 << 20) {
		t.Errorf("Take(1 MiB) = true with 0 kB available (credit=%d)", credit.Load())
	}

	// With only 1 MiB available (< 64 MiB wall), backpressure must hold across subsequent requests.
	writeFile(t, root, "proc/meminfo", "MemTotal:        4194304 kB\nMemAvailable:       1024 kB\n")
	granted := 0
	for range 1000 {
		if Take(1 << 20) {
			granted++
		}
	}
	if granted != 0 {
		t.Fatalf("granted %d/1000 1 MiB Take requests with 1 MiB available (credit=%d)", granted, credit.Load())
	}
}

func TestInstalledMemAvailableZeroWithCgroup(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/meminfo", "MemTotal:        4194304 kB\nMemAvailable:          0 kB\n")
	writeFile(t, root, "proc/self/cgroup", "0::/app\n")
	writeFile(t, root, "sys/fs/cgroup/app/memory.max", "2147483648\n")
	writeFile(t, root, "sys/fs/cgroup/app/memory.current", "1073741824\n")
	writeFile(t, root, "sys/fs/cgroup/app/memory.stat", "inactive_file 0\nactive_file 0\n")

	left, most := installed(root)
	if most != 2<<30 || left == nil {
		t.Fatalf("installed() = (%v, %d), want non-nil and %d", left != nil, most, int64(2<<30))
	}
	if got := left(); got != 0 {
		t.Fatalf("left() = %d, want 0 when host MemAvailable is 0 kB", got)
	}
}

func TestInstalledNoMemAvailableNoCgroup(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/meminfo", "MemTotal:        4194304 kB\n")
	writeFile(t, root, "proc/self/cgroup", "0::/\n")

	left, most := installed(root)
	if most != 4<<30 {
		t.Fatalf("most = %d, want %d", most, int64(4<<30))
	}
	if left == nil {
		t.Fatal("left = nil, want non-nil returning most")
	}
	if got := left(); got != most {
		t.Fatalf("left() = %d, want %d (most)", got, most)
	}
}

func TestInstalledMemAvailablePositive(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/meminfo", "MemTotal:        4194304 kB\nMemAvailable:     524288 kB\n")
	writeFile(t, root, "proc/self/cgroup", "0::/\n")

	left, most := installed(root)
	if most != 4<<30 || left == nil {
		t.Fatalf("installed() = (%v, %d), want non-nil and %d", left != nil, most, int64(4<<30))
	}
	if got := left(); got != 512<<20 {
		t.Fatalf("left() = %d, want %d", got, int64(512<<20))
	}
}
