// Package memtrim gives memory back after a large sync or a large answer (as brightville's does after a large upload). A 5 MB feed of 3,000
// events leaves Go's heap larger than the process needs, and glibc (SQLite's copies, the C side of the driver) keeps what it
// freed; neither returns it by itself on a small machine, so a second after the last sync both are told to. The image sets
// MALLOC_ARENA_MAX=2, since glibc opens an arena per thread and a trim only reaches the ones it can.
package memtrim

/*
#include <malloc.h>
*/
import "C"

import (
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// Delay is how long after the last Soon the memory is given back (the response is out by then).
const Delay = time.Second

var (
	mu    sync.Mutex
	timer *time.Timer
	// trim is what runs when the time has come (a test counts it).
	trim = Now
	// delay is Delay, shorter in a test.
	delay = Delay
	// asked counts the calls of Soon (tests of the callers look at it).
	asked atomic.Int64
)

// Asked is how often Soon was called so far.
func Asked() int64 { return asked.Load() }

// Soon asks for the memory to be given back after Delay; a call before then moves it back, so a round of syncs is trimmed
// once, after the last.
func Soon() {
	asked.Add(1)
	mu.Lock()
	defer mu.Unlock()
	if timer == nil {
		timer = time.AfterFunc(delay, func() { trim() })
		return
	}
	timer.Reset(delay)
}

// Now collects the garbage, returns Go's free pages to the system, and has glibc return its free memory.
func Now() {
	debug.FreeOSMemory()
	C.malloc_trim(0)
}
