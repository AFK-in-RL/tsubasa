// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package memory says how much of it this program holds, and may.
package memory

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync/atomic"
)

// Limit is how many bytes this program is told to keep within; math.MaxInt64: it is not told.
func Limit() int64 { return debug.SetMemoryLimit(-1) }

// Short says that they are few, as those of a phone's VPN: the system ends that the moment it
// passes 50 MB. What each of many connections may hold is less then, for together they hold as
// much as there are of them.
func Short() bool { return Limit() < 128<<20 }

// Live is what was in use when garbage was last collected.
func Live() uint64 { return read("/gc/heap/live:bytes")[0].Value.Uint64() }

// Held is what this program has of the system's memory, by the count that the limit is on.
func Held() uint64 {
	of := read("/memory/classes/total:bytes", "/memory/classes/heap/released:bytes")
	return of[0].Value.Uint64() - of[1].Value.Uint64()
}

// Room is how many more bytes may come into use within the limit: what is left of it by what is
// in use, by stacks, by what lies between one thing and the next and by the runtime's own, less a
// sixteenth for garbage: with nothing to go round in the collector runs all the time. It is full
// if it would be past the limit without any.
func Room() (left uint64, full bool) {
	of := read("/memory/classes/total:bytes", "/memory/classes/heap/released:bytes", "/memory/classes/heap/objects:bytes",
		"/memory/classes/heap/free:bytes", "/gc/heap/live:bytes")
	at := func(i int) int64 { return int64(of[i].Value.Uint64()) }
	beside := at(0) - at(1) - at(2) - at(3)
	n := Limit() - beside - at(4)
	return uint64(max(n-Limit()/16, 0)), n < 0
}

// Full says that memory is short, and there is none. It is backpressure: what comes anew is to wait.
func Full() bool {
	if !Short() {
		return false
	}
	_, full := Room()
	return full
}

func read(names ...string) []metrics.Sample {
	of := make([]metrics.Sample, len(names))
	for i, name := range names {
		of[i].Name = name
	}
	metrics.Read(of)
	return of
}

// EachCollection has f called after each collection of garbage until stop. The nearer the limit
// the more often they come.
func EachCollection(f func()) (stop func()) {
	var over atomic.Bool
	var next func()
	next = func() {
		runtime.SetFinalizer(&struct{ _ *int }{}, func(any) {
			if !over.Load() {
				f()
				next()
			}
		})
	}
	next()
	return func() { over.Store(true) }
}
