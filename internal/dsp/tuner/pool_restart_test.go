package tuner

import (
	"testing"
	"time"
)

// processWithin runs bank.Process(chunk) on a goroutine and fails the test if
// it does not return within d. A bank whose worker pool was closed used to
// block forever in its first Process after Close (the barrier waits on workers
// that have exited), so the deadline is the regression's failure mode.
func processWithin(t *testing.T, d time.Duration, process func([]complex64), chunk []complex64) {
	t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		process(chunk)
	}()
	select {
	case r := <-done:
		if r != nil {
			t.Fatalf("Process after Close panicked: %v", r)
		}
	case <-time.After(d):
		t.Fatalf("Process after Close did not return within %v", d)
	}
}

// TestDDCBankProcessAfterCloseRestartsWorkers: the wideband engine closes its
// bank when Run stops and runs the same bank again after an SDR reacquire, so
// a Process after Close must work (and still fan out across workers).
func TestDDCBankProcessAfterCloseRestartsWorkers(t *testing.T) {
	b := NewDDCBankForPlan(3_000_000, 48_000, 0.05, 212_500, 144_000)
	got := make([]int, 2)
	for i, o := range []float64{-37_500, 212_500} {
		i := i
		if _, err := b.AddTapAtRate(o, 144_000, func(out []complex64) { got[i] += len(out) }); err != nil {
			t.Fatal(err)
		}
	}
	b.EnableWorkers(2)
	if b.pool == nil {
		t.Fatal("EnableWorkers(2) left a 2-tap DDC bank serial")
	}
	gen := newToneGen(3_000_000, 0.2, -37_500, 212_500)
	b.Process(gen.Next(8192))
	b.Close()
	got[0], got[1] = 0, 0
	processWithin(t, 2*time.Second, b.Process, gen.Next(8192))
	defer b.Close()
	for i, n := range got {
		if n == 0 {
			t.Errorf("tap %d produced no output after restart", i)
		}
	}
	if b.pool == nil {
		t.Error("bank ran serially after restart; want its worker pool back")
	}
}

// TestChannelizerBankProcessAfterCloseRestartsWorkers is the same check for the
// polyphase bank, whose workers start at parallelTapThreshold taps.
func TestChannelizerBankProcessAfterCloseRestartsWorkers(t *testing.T) {
	b, caps := buildDenseChannelizer()
	b.EnableWorkers(4)
	if b.pool == nil {
		t.Fatalf("EnableWorkers(4) left %d taps serial", len(b.taps))
	}
	gen := newToneGen(10_000_000, 0.2, benchDenseOffsets()...)
	b.Process(gen.Next(8192))
	b.Close()
	for i := range caps {
		caps[i] = caps[i][:0]
	}
	processWithin(t, 2*time.Second, b.Process, gen.Next(8192))
	defer b.Close()
	for i, c := range caps {
		if len(c) == 0 {
			t.Fatalf("tap %d produced no output after restart", i)
		}
	}
	if b.pool == nil {
		t.Error("bank ran serially after restart; want its worker pool back")
	}
}
