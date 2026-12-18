package memtrim

import (
	"sync/atomic"
	"testing"
	"time"
)

// A round of syncs asks many times; the memory is given back once, after the last ask.
func TestSoonTrimsOnceAfterTheLastCall(t *testing.T) {
	var runs atomic.Int32
	trim, delay = func() { runs.Add(1) }, 50*time.Millisecond
	t.Cleanup(func() { trim, delay, timer = Now, Delay, nil })
	timer = nil
	for range 5 {
		Soon()
		time.Sleep(20 * time.Millisecond)
	}
	if runs.Load() != 0 {
		t.Fatalf("trimmed %d times while calls still came", runs.Load())
	}
	time.Sleep(150 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("trimmed %d times, want once after the last call", runs.Load())
	}
	Soon()
	time.Sleep(150 * time.Millisecond)
	if runs.Load() != 2 {
		t.Fatalf("trimmed %d times, want once more after a new call", runs.Load())
	}
}

func TestNowRuns(t *testing.T) { Now() }
