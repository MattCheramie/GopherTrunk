package cchunt

import (
	"context"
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
type fakeDecoder struct {
	alive atomic.Bool
	// locks is the set of frequencies that carry a control channel. Empty
	// means every hunted frequency locks.
	mu    sync.Mutex
	locks map[uint32]bool
}

func (f *fakeDecoder) run(ctx context.Context, bus *events.Bus) {
	sub := bus.Subscribe()
	go func() {
		defer sub.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-sub.C:
				if !ok {
					return
				}
				p, isProgress := ev.Payload.(trunking.HuntProgress)
				if ev.Kind != events.KindHuntProgress || !isProgress || !f.alive.Load() {
					continue
				}
				f.mu.Lock()
				carries := len(f.locks) == 0 || f.locks[p.AttemptedFreqHz]
				f.mu.Unlock()
				if carries {
					bus.Publish(events.Event{
						Kind:    events.KindCCLocked,
						Payload: fakeLock{freq: p.AttemptedFreqHz, nac: 0x293},
					})
				}
			}
		}
	}()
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
func TestSwapTunerRehuntsALockedSystem(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	const cc = 859_237_500
	old := &fakeTuner{}
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          old,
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
	dec := &fakeDecoder{}
	dec.alive.Store(true)
	dec.run(ctx, bus)

	watch := bus.Subscribe()
	defer watch.Close()

	go func() { _ = sup.Run(ctx) }()
	waitFor(t, "the first lock", func() bool { return stateOf(sup, "MSP") == StateLocked })

	// The SDR drops: the decoder goes quiet without a cc.lost (nothing in
	// the pipeline saw the control channel go away; the samples stopped).
	dec.alive.Store(false)
	time.Sleep(300 * time.Millisecond) // well past a park tick
	if got := stateOf(sup, "MSP"); got != StateLocked {
		t.Fatalf("state before the swap = %q, want locked (the fixture must park)", got)
	}

	// The daemon reopens the SDR, rebuilds the decoder and swaps the tuner.
	fresh := &fakeTuner{}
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
	waitFor(t, "the lock to come back", func() bool { return stateOf(sup, "MSP") == StateLocked })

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
	sup, err := New(Options{
		Bus:   bus,
		Tuner: old,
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
	dec := &fakeDecoder{}
	dec.alive.Store(true)
	dec.run(ctx, bus)
	go func() { _ = sup.Run(ctx) }()
	waitFor(t, "A to lock", func() bool { return stateOf(sup, "A") == StateLocked })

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
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          &fakeTuner{},
		Systems:        []trunking.System{{Name: "S", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{cc}}},
		Dwell:          100 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dec := &fakeDecoder{}
	dec.alive.Store(true)
	dec.run(ctx, bus)
	go func() { _ = sup.Run(ctx) }()
	waitFor(t, "the lock", func() bool { return stateOf(sup, "S") == StateLocked })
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
