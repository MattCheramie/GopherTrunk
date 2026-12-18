package cchunt

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// fakeDecoder stands in for the control decoder: it answers a hunt's
// HuntProgress with a cc.locked for that frequency, as a pipeline that found
// its control channel does. While it is "dead" it answers nothing, which is
// the state of a decoder whose SDR dropped off USB, and of the decoder
// rebuilt for the reopened SDR until a hunt gives it a pipeline.
//
// It repeats its answer until the hunt round that asked has taken it. The
// hunter discards whatever is queued for it once it has tuned (events from
// before this candidate), and a real pipeline locks tens of milliseconds
// after it is built, long after that. A stand-in that answers in the same
// instant can land in the discard: the supervisor's state then reads locked
// (its listener saw the event) while the hunt round waits out its dwell and
// fails. That is how the first version of these tests failed on a loaded CI
// runner, and with a tuner that takes 5 ms to tune it fails every time.
type fakeDecoder struct {
	alive atomic.Bool
	// cache is the supervisor's lock cache. The hunter writes it when its
	// own wait saw the lock, which is how the stand-in knows its answer was
	// taken.
	cache *trunking.Cache
	// locks is the set of frequencies that carry a control channel. Empty
	// means every hunted frequency locks.
	mu    sync.Mutex
	locks map[uint32]bool
	// owed is the hunt round still waiting for its lock.
	owed *trunking.HuntProgress
}

// newFakeDecoder returns a live stand-in and the lock cache the supervisor
// under test has to be given (Options.Cache).
func newFakeDecoder(t *testing.T) *fakeDecoder {
	t.Helper()
	cache, err := trunking.OpenCache(filepath.Join(t.TempDir(), "cc-cache.json"))
	if err != nil {
		t.Fatalf("OpenCache: %v", err)
	}
	f := &fakeDecoder{cache: cache}
	f.alive.Store(true)
	return f
}

// settled reports that no hunt round is still owed a lock: every answer the
// stand-in gave has been taken by the round that asked for it.
func (f *fakeDecoder) settled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owed == nil
}

// taken reports whether the hunt round p has recorded its lock.
func (f *fakeDecoder) taken(p trunking.HuntProgress) bool {
	e, ok := f.cache.Get(p.System)
	return ok && e.LastFrequencyHz == p.AttemptedFreqHz && !e.LastLockAt.Before(p.At)
}

func (f *fakeDecoder) run(ctx context.Context, bus *events.Bus) {
	sub := bus.Subscribe()
	answer := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.owed == nil {
			return
		}
		// A dead decoder has no pipeline, and gets none back by coming
		// alive: only the next hunt round gives it one.
		if !f.alive.Load() || f.taken(*f.owed) {
			f.owed = nil
			return
		}
		bus.Publish(events.Event{
			Kind:    events.KindCCLocked,
			Payload: fakeLock{freq: f.owed.AttemptedFreqHz, nac: 0x293},
		})
	}
	go func() {
		defer sub.Close()
		again := time.NewTicker(5 * time.Millisecond)
		defer again.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-again.C:
				answer()
			case ev, ok := <-sub.C:
				if !ok {
					return
				}
				p, isProgress := ev.Payload.(trunking.HuntProgress)
				if ev.Kind != events.KindHuntProgress || !isProgress {
					continue
				}
				f.mu.Lock()
				f.owed = nil
				if f.alive.Load() && (len(f.locks) == 0 || f.locks[p.AttemptedFreqHz]) {
					f.owed = &p
				}
				f.mu.Unlock()
				answer()
			}
		}
	}()
}

// runUntilTestEnd runs sup in the background and holds the test's clean-up
// until Run has returned. A hunt round that locks writes the lock cache (a
// temporary file, then a rename) from inside Run, and the cache of these
// tests lives in t.TempDir(): a write that lands while that directory is
// being removed fails the test with "TempDir RemoveAll cleanup: directory
// not empty", as one CI run did. The caller cancels ctx; its deferred cancel
// runs before any Cleanup, and this Cleanup, registered after the TempDir's,
// runs before the directory is removed.
func runUntilTestEnd(t *testing.T, ctx context.Context, sup *Supervisor) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = sup.Run(ctx)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the supervisor did not stop within 5 s of the test's end")
		}
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func stateOf(sup *Supervisor, name string) HuntState {
	for _, st := range sup.Snapshot() {
		if st.Name == name {
			return st.State
		}
	}
	return ""
}

// TestSwapTunerRehuntsALockedSystem is the #1487 regression. A Motorola
// control SDR dropped off USB while its system was locked and came back a
// second later. The daemon reopened it and swapped the tuner; the supervisor,
// parked on the locked system, never hunted again, so the reopened SDR was
// never tuned and the rebuilt decoder never got a pipeline: 17 hours without
// a decode, with the SDR streaming and nothing above INFO in the log.
//
// After a swap the supervisor must end the lock, say so on the bus, and tune
// the NEW handle to the control channel.
//
// It runs twice: with a tuner that returns at once, and with one that takes
// 5 ms, so that the stand-in decoder's first answer always lands before the
// hunter's discard (see fakeDecoder) and the round has to take a later one.
func TestSwapTunerRehuntsALockedSystem(t *testing.T) {
	t.Run("tuner returns at once", func(t *testing.T) { testSwapTunerRehuntsALockedSystem(t, 0) })
	t.Run("tuner takes 5 ms", func(t *testing.T) { testSwapTunerRehuntsALockedSystem(t, 5*time.Millisecond) })
}

// slowTuner is a fakeTuner whose tune takes time, as every real tuner's does.
type slowTuner struct {
	fakeTuner
	takes time.Duration
}

func (s *slowTuner) SetCenterFreq(hz uint32) error {
	time.Sleep(s.takes)
	return s.fakeTuner.SetCenterFreq(hz)
}

func testSwapTunerRehuntsALockedSystem(t *testing.T, tuneTakes time.Duration) {
	bus := events.NewBus(64)
	defer bus.Close()
	const cc = 859_237_500
	old := &slowTuner{takes: tuneTakes}
	dec := newFakeDecoder(t)
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          old,
		Cache:          dec.cache,
		Systems:        []trunking.System{{Name: "MSP", Protocol: trunking.ProtocolMotorola, ControlChannels: []uint32{cc}}},
		Dwell:          200 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
		MaxBackoff:     40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dec.run(ctx, bus)

	watch := bus.Subscribe()
	defer watch.Close()

	runUntilTestEnd(t, ctx, sup)
	// Locked AND settled: the hunt round itself took the lock, so the
	// supervisor is parked on it, which is the state #1487 was stuck in.
	waitFor(t, "the first lock", func() bool { return stateOf(sup, "MSP") == StateLocked && dec.settled() })

	// The SDR drops: the decoder goes quiet without a cc.lost (nothing in
	// the pipeline saw the control channel go away; the samples stopped).
	dec.alive.Store(false)
	time.Sleep(300 * time.Millisecond) // well past a park tick
	if got := stateOf(sup, "MSP"); got != StateLocked {
		t.Fatalf("state before the swap = %q, want locked (the fixture must park)", got)
	}

	// The daemon reopens the SDR, rebuilds the decoder and swaps the tuner.
	fresh := &slowTuner{takes: tuneTakes}
	dec.alive.Store(true)
	rehunting, err := sup.SwapTuner(fresh)
	if err != nil {
		t.Fatalf("SwapTuner: %v", err)
	}
	if len(rehunting) != 1 || rehunting[0] != "MSP" {
		t.Errorf("SwapTuner reported %v as hunting again, want [MSP]", rehunting)
	}

	waitFor(t, "the reopened SDR to be tuned to the control channel", func() bool {
		for _, hz := range fresh.tuned() {
			if hz == cc {
				return true
			}
		}
		return false
	})
	waitFor(t, "the lock to come back", func() bool { return stateOf(sup, "MSP") == StateLocked && dec.settled() })

	// The lock's end has to reach the bus, with the payload the lock came
	// with, before the new lock: metrics and alerts follow these two events.
	var sawLost, lockAfterLost bool
	deadline := time.After(time.Second)
drain:
	for {
		select {
		case ev := <-watch.C:
			switch ev.Kind {
			case events.KindCCLost:
				lp, ok := ev.Payload.(fakeLock)
				if !ok || lp.freq != cc || lp.nac != 0x293 {
					t.Errorf("cc.lost payload = %#v, want the lock's own payload", ev.Payload)
				}
				sawLost = true
			case events.KindCCLocked:
				if sawLost {
					lockAfterLost = true
					break drain
				}
			}
		case <-deadline:
			break drain
		}
	}
	if !sawLost {
		t.Error("no cc.lost was published for the lock the swap ended")
	}
	if !lockAfterLost {
		t.Error("no cc.locked followed the cc.lost")
	}
	if n := len(old.tuned()); n != 1 {
		t.Errorf("the dead handle was tuned %d times, want 1 (the first hunt only)", n)
	}
}

// TestSwapTunerHuntsTheSameSystemFirst: with two systems sharing the control
// SDR, a swap hands the SDR back to the system that was locked. The SDR
// dropped; that system's control channel did not go away, and moving on to
// the next system would park there if it locks.
func TestSwapTunerHuntsTheSameSystemFirst(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	const ccA, ccB = 851_000_000, 852_000_000
	old := &fakeTuner{}
	dec := newFakeDecoder(t)
	sup, err := New(Options{
		Bus:   bus,
		Tuner: old,
		Cache: dec.cache,
		Systems: []trunking.System{
			{Name: "A", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{ccA}},
			{Name: "B", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{ccB}},
		},
		Dwell:          150 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
		MaxBackoff:     40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dec.run(ctx, bus)
	runUntilTestEnd(t, ctx, sup)
	waitFor(t, "A to lock", func() bool { return stateOf(sup, "A") == StateLocked && dec.settled() })

	fresh := &fakeTuner{}
	if _, err := sup.SwapTuner(fresh); err != nil {
		t.Fatalf("SwapTuner: %v", err)
	}
	waitFor(t, "a tune on the reopened SDR", func() bool { return len(fresh.tuned()) > 0 })
	if first := fresh.tuned()[0]; first != ccA {
		t.Errorf("first tune after the swap = %d Hz, want A's control channel %d", first, ccA)
	}
}

// TestSwapTunerHuntsAFailedSystemAtOnce: a system whose last round failed is
// waiting out a back-off that was earned through the handle that died. The
// reopened SDR is new evidence, so it is hunted without the wait.
func TestSwapTunerHuntsAFailedSystemAtOnce(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	const cc = 851_000_000
	old := &fakeTuner{}
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          old,
		Systems:        []trunking.System{{Name: "S", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{cc}}},
		Dwell:          30 * time.Millisecond,
		InitialBackoff: time.Hour, // never elapses in the test
		MaxBackoff:     time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = sup.Run(ctx) }()
	waitFor(t, "the first round to fail", func() bool { return stateOf(sup, "S") == StateFailed })

	fresh := &fakeTuner{}
	rehunting, err := sup.SwapTuner(fresh)
	if err != nil {
		t.Fatalf("SwapTuner: %v", err)
	}
	if len(rehunting) != 0 {
		t.Errorf("SwapTuner reported %v as having been locked, want none", rehunting)
	}
	waitFor(t, "the failed system to be hunted on the reopened SDR", func() bool { return len(fresh.tuned()) > 0 })
}

// TestSwapTunerLeavesAHeldSystemAlone: an operator hold outranks the swap.
func TestSwapTunerLeavesAHeldSystemAlone(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	const cc = 851_000_000
	dec := newFakeDecoder(t)
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          &fakeTuner{},
		Cache:          dec.cache,
		Systems:        []trunking.System{{Name: "S", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{cc}}},
		Dwell:          100 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dec.run(ctx, bus)
	runUntilTestEnd(t, ctx, sup)
	waitFor(t, "the lock", func() bool { return stateOf(sup, "S") == StateLocked && dec.settled() })
	if !sup.Hold("S") {
		t.Fatal("Hold(S) = false")
	}

	fresh := &fakeTuner{}
	rehunting, err := sup.SwapTuner(fresh)
	if err != nil {
		t.Fatalf("SwapTuner: %v", err)
	}
	if len(rehunting) != 0 {
		t.Errorf("SwapTuner ended the lock of held system(s) %v", rehunting)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(fresh.tuned()); n != 0 {
		t.Errorf("a held system was tuned %d times after the swap, want 0", n)
	}
}
