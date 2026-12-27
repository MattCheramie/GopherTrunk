package cchunt

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// fakeTuner records every SetCenterFreq call.
type fakeTuner struct {
	mu    sync.Mutex
	calls []uint32
	err   error
}

func (f *fakeTuner) SetCenterFreq(hz uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, hz)
	return f.err
}

func (f *fakeTuner) tuned() []uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]uint32, len(f.calls))
	copy(out, f.calls)
	return out
}

// fakeLock is a payload satisfying trunking.LockedPayload so the
// supervisor's listen() goroutine accepts our synthetic cc.locked.
type fakeLock struct {
	freq uint32
	nac  uint16
}

func (f fakeLock) LockedFrequencyHz() uint32 { return f.freq }
func (f fakeLock) LockedNAC() uint16         { return f.nac }

func TestSupervisorFailsClosedWhenNothingLocks(t *testing.T) {
	bus := events.NewBus(32)
	defer bus.Close()
	tuner := &fakeTuner{}
	sys := trunking.System{
		Name:            "Demo",
		Protocol:        trunking.ProtocolP25,
		ControlChannels: []uint32{851_000_000, 852_000_000},
	}
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          tuner,
		Systems:        []trunking.System{sys},
		Dwell:          50 * time.Millisecond,
		InitialBackoff: 50 * time.Millisecond,
		MaxBackoff:     200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Capture HuntFailed events.
	sub := bus.Subscribe()
	defer sub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = sup.Run(ctx) }()

	// Wait until we see KindHuntFailed for the Demo system.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind == events.KindHuntFailed {
				if f, ok := ev.Payload.(trunking.HuntFailed); ok && f.System == "Demo" {
					cancel()
					// Drain remaining events briefly so the goroutine exits.
					done := make(chan struct{})
					go func() { time.Sleep(100 * time.Millisecond); close(done) }()
					<-done
					if calls := tuner.tuned(); len(calls) < 2 {
						t.Errorf("tuner saw %d retunes, want at least 2 (both CCs)", len(calls))
					}
					snap := sup.Snapshot()
					if len(snap) != 1 || snap[0].Name != "Demo" {
						t.Fatalf("snapshot = %+v", snap)
					}
					if snap[0].State != StateFailed {
						t.Errorf("snapshot state = %q, want failed", snap[0].State)
					}
					return
				}
			}
		case <-deadline:
			cancel()
			t.Fatal("never saw KindHuntFailed for Demo")
		}
	}
}

// TestSupervisorCampsIdleConventionalDMR is the regression for issue
// #1036. A conventional DMR (IPSC) repeater has no continuous control
// channel — it sits silent until someone keys up. The supervisor must
// camp on such a channel and wait, NOT treat an idle (no-lock) hunt
// round as a failure. The old path ran markFailed → KindHuntFailed WARN
// + StateFailed + exponential backoff, which is exactly the "hunt failure
// with no control-channel lock" symptom operators reported.
func TestSupervisorCampsIdleConventionalDMR(t *testing.T) {
	bus := events.NewBus(32)
	defer bus.Close()
	tuner := &fakeTuner{}
	sys := trunking.System{
		Name:            "ConvDMR",
		Protocol:        trunking.ProtocolDMRTier2,
		ControlChannels: []uint32{451_000_000},
	}
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          tuner,
		Systems:        []trunking.System{sys},
		Dwell:          40 * time.Millisecond,
		InitialBackoff: 40 * time.Millisecond,
		MaxBackoff:     160 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	sub := bus.Subscribe()
	defer sub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = sup.Run(ctx) }()

	// The channel never locks (no cc.locked is injected). Success = the
	// system reaches StateCamped and STAYS there while it keeps re-dwelling,
	// with NO KindHuntFailed ever fired for it. Reaching StateCamped is itself
	// proof of the fix (the old code only ever produced StateFailed here).
	//
	// The durability half matters as much as reaching it. startRound used to
	// overwrite StateCamped with StateHunting at the top of every round, so the
	// state was set for microseconds out of each ~40 ms dwell: the operator-facing
	// "camped" badge never rendered, markCamped's transitioned guard logged every
	// round instead of once, and a level-sampling test like this one lost the race
	// the majority of the time under load. Sampling once is therefore not enough —
	// require the state to still read camped across several further rounds.
	const wantCampedRounds = 3
	deadline := time.After(2 * time.Second)
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	campedAtTunes := -1
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind == events.KindHuntFailed {
				if f, ok := ev.Payload.(trunking.HuntFailed); ok && f.System == "ConvDMR" {
					t.Fatalf("idle conventional DMR emitted KindHuntFailed; want camped (issue #1036)")
				}
			}
		case <-poll.C:
			state := sup.Snapshot()[0].State
			tunes := len(tuner.tuned())
			if campedAtTunes < 0 {
				if state == StateCamped {
					campedAtTunes = tunes
				}
				continue
			}
			// Camped once — it must not fall back to hunting while it keeps
			// re-dwelling on the same idle channel.
			if state != StateCamped {
				t.Fatalf("camped system reverted to %q after %d further tunes; "+
					"StateCamped must persist across camped re-dwells (issue #1036)",
					state, tunes-campedAtTunes)
			}
			if tunes-campedAtTunes >= wantCampedRounds {
				return
			}
		case <-deadline:
			t.Fatalf("conventional DMR never camped: state=%q tunes=%d (issue #1036)",
				sup.Snapshot()[0].State, len(tuner.tuned()))
		}
	}
}

// TestSupervisorCampedStateSurvivesNextRound is the direct, timing-free
// regression for the state-clobber half of issue #1036: startRound wrote
// StateHunting unconditionally, so the StateCamped that markCamped had just set
// was gone before the next dwell began. Driving the two calls in sequence pins
// the ordering without depending on the scheduler.
func TestSupervisorCampedStateSurvivesNextRound(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sup, err := New(Options{
		Bus:   bus,
		Tuner: &fakeTuner{},
		Systems: []trunking.System{{
			Name:            "ConvDMR",
			Protocol:        trunking.ProtocolDMRTier2,
			ControlChannels: []uint32{451_000_000},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// First round: genuinely acquiring, so it reports hunting.
	sup.startRound("ConvDMR")
	if got := sup.Snapshot()[0].State; got != StateHunting {
		t.Fatalf("first round state = %q, want %q", got, StateHunting)
	}

	sup.markCamped("ConvDMR")
	if got := sup.Snapshot()[0].State; got != StateCamped {
		t.Fatalf("state after markCamped = %q, want %q", got, StateCamped)
	}

	// The next re-dwell IS the camp — it must not reset the state.
	sup.startRound("ConvDMR")
	if got := sup.Snapshot()[0].State; got != StateCamped {
		t.Fatalf("state after the next round = %q, want %q to persist (issue #1036)", got, StateCamped)
	}
}

// TestSupervisorMarkCampedLogsOnce pins the de-spam guard in markCamped. It
// computes transitioned := rt.state != StateCamped so a quiet channel logs on
// entry only; because startRound reset the state between every pair of calls,
// that was always true and an idle conventional channel emitted the INFO line
// every dwell — roughly 25 lines a second, forever.
func TestSupervisorMarkCampedLogsOnce(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	var buf lockedBuffer
	sup, err := New(Options{
		Bus:   bus,
		Tuner: &fakeTuner{},
		Log:   slog.New(slog.NewTextHandler(&buf, nil)),
		Systems: []trunking.System{{
			Name:            "ConvDMR",
			Protocol:        trunking.ProtocolDMRTier2,
			ControlChannels: []uint32{451_000_000},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Five camped rounds, each preceded by the round start the hunt loop runs.
	for i := 0; i < 5; i++ {
		sup.startRound("ConvDMR")
		sup.markCamped("ConvDMR")
	}

	if n := strings.Count(buf.String(), "camped on conventional channel"); n != 1 {
		t.Errorf("logged the camp line %d times across 5 camped rounds, want 1 (issue #1036)", n)
	}
}

// lockedBuffer is a concurrency-safe io.Writer for capturing slog output.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestSupervisorLocksAndParks(t *testing.T) {
	bus := events.NewBus(32)
	defer bus.Close()
	tuner := &fakeTuner{}
	sys := trunking.System{
		Name:            "Locks",
		Protocol:        trunking.ProtocolP25,
		ControlChannels: []uint32{851_000_000, 852_000_000},
	}
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          tuner,
		Systems:        []trunking.System{sys},
		Dwell:          200 * time.Millisecond,
		InitialBackoff: 50 * time.Millisecond,
		MaxBackoff:     100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = sup.Run(ctx) }()

	// Give the supervisor a moment to start hunting, then publish a
	// cc.locked for the second candidate.
	time.Sleep(80 * time.Millisecond)
	bus.Publish(events.Event{
		Kind:    events.KindCCLocked,
		Payload: fakeLock{freq: 852_000_000, nac: 0xBEEF},
	})

	// Snapshot should report StateLocked within the dwell window.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		snap := sup.Snapshot()
		if len(snap) == 1 && snap[0].State == StateLocked && snap[0].LockedFreqHz == 852_000_000 {
			if snap[0].NAC != 0xBEEF {
				t.Errorf("NAC = %X, want BEEF", snap[0].NAC)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("snapshot never reached StateLocked: %+v", sup.Snapshot())
}

func TestSupervisorHoldAndResume(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sup, err := New(Options{
		Bus:     bus,
		Tuner:   &fakeTuner{},
		Systems: []trunking.System{{Name: "H", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{1}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sup.Hold("H") {
		t.Fatal("Hold('H') = false")
	}
	if got := sup.Snapshot()[0].State; got != StateHeld {
		t.Errorf("state after Hold = %q, want held", got)
	}
	if sup.Hold("missing") {
		t.Errorf("Hold('missing') = true, want false")
	}
	if !sup.Resume("H") {
		t.Fatal("Resume('H') = false")
	}
	if got := sup.Snapshot()[0].State; got != StateIdle {
		t.Errorf("state after Resume = %q, want idle", got)
	}
}

func TestSupervisorPauseAllResumeAll(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sup, err := New(Options{
		Bus:   bus,
		Tuner: &fakeTuner{},
		Systems: []trunking.System{
			{Name: "A", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{1}},
			{Name: "B", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{2}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	sup.PauseAll()
	for _, st := range sup.Snapshot() {
		if st.State != StateHeld {
			t.Errorf("system %s state after PauseAll = %q, want held", st.Name, st.State)
		}
	}
	// Idempotent.
	sup.PauseAll()
	for _, st := range sup.Snapshot() {
		if st.State != StateHeld {
			t.Errorf("system %s not held after second PauseAll", st.Name)
		}
	}

	sup.ResumeAll()
	for _, st := range sup.Snapshot() {
		if st.State != StateIdle {
			t.Errorf("system %s state after ResumeAll = %q, want idle", st.Name, st.State)
		}
	}
}

// TestSupervisorParksAfterLateLock is the regression for the flapping
// "CC hunt failed · candidates exhausted" a TETRA system shows while it is
// actually locked and decoding. A cc.locked edge can land AFTER a hunt round has
// already failed and backed off (TETRA cold acquisition outlasting the dwell);
// an edge-triggered decoder then never re-emits cc.locked, so every subsequent
// re-hunt exhausts the dwell. The supervisor must PARK a system it already knows
// is StateLocked instead of re-hunting it — and a later cc.lost (from the
// protocol's lock-loss watchdog) must un-park it so a genuinely dead carrier
// still recovers.
func TestSupervisorParksAfterLateLock(t *testing.T) {
	bus := events.NewBus(128)
	defer bus.Close()
	tuner := &fakeTuner{}
	sys := trunking.System{
		Name:            "Late",
		Protocol:        trunking.ProtocolP25,
		ControlChannels: []uint32{851_000_000}, // single candidate
	}
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          tuner,
		Systems:        []trunking.System{sys},
		Dwell:          40 * time.Millisecond,
		InitialBackoff: 120 * time.Millisecond,
		MaxBackoff:     120 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	sub := bus.Subscribe()
	defer sub.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = sup.Run(ctx) }()

	waitKind := func(kind events.Kind, within time.Duration) bool {
		deadline := time.After(within)
		for {
			select {
			case ev := <-sub.C:
				if ev.Kind == kind {
					return true
				}
			case <-deadline:
				return false
			}
		}
	}
	countKind := func(kind events.Kind, window time.Duration) int {
		n := 0
		deadline := time.After(window)
		for {
			select {
			case ev := <-sub.C:
				if ev.Kind == kind {
					n++
				}
			case <-deadline:
				return n
			}
		}
	}

	// The first hunt fails (nothing locks within the dwell) — the scenario the
	// fix targets: a failure BEFORE any lock is observed.
	if !waitKind(events.KindHuntFailed, 2*time.Second) {
		t.Fatal("never saw the initial HuntFailed")
	}
	// A late lock lands during the ensuing backoff (no hunt in flight).
	bus.Publish(events.Event{Kind: events.KindCCLocked, Payload: fakeLock{freq: 851_000_000}})

	// The supervisor must reach StateLocked and stay parked there.
	lockedDeadline := time.Now().Add(time.Second)
	for {
		if sup.Snapshot()[0].State == StateLocked {
			break
		}
		if time.Now().After(lockedDeadline) {
			t.Fatalf("never reached StateLocked: %+v", sup.Snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Parked: no further HuntFailed across several would-be backoff rounds.
	if got := countKind(events.KindHuntFailed, 500*time.Millisecond); got != 0 {
		t.Errorf("saw %d HuntFailed after the lock — the supervisor re-hunts an already-locked system instead of parking", got)
	}
	if st := sup.Snapshot()[0].State; st != StateLocked {
		t.Errorf("state after parking = %q, want locked", st)
	}

	// A cc.lost un-parks the system and a fresh hunt begins (recovery).
	bus.Publish(events.Event{Kind: events.KindCCLost, Payload: fakeLock{freq: 851_000_000}})
	if !waitKind(events.KindHuntProgress, time.Second) {
		t.Error("no new hunt round after cc.lost — a dead carrier would never recover")
	}
}

func TestSupervisorForceRetuneClearsBackoff(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          &fakeTuner{},
		Systems:        []trunking.System{{Name: "R", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{1}}},
		InitialBackoff: time.Hour,
		MaxBackoff:     time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark as failed with a long backoff.
	sup.markFailed("R")
	if sup.backoffRemaining("R") <= 0 {
		t.Fatal("expected non-zero backoff after markFailed")
	}
	if !sup.ForceRetune("R") {
		t.Fatal("ForceRetune('R') = false")
	}
	if sup.backoffRemaining("R") > 0 {
		t.Errorf("backoff not cleared after ForceRetune")
	}
}

func TestSupervisorSwapTuner(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	t1 := &fakeTuner{}
	sup, err := New(Options{
		Bus:     bus,
		Tuner:   t1,
		Systems: []trunking.System{{Name: "S", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{1}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := sup.currentTuner(); got != t1 {
		t.Fatalf("currentTuner = %v, want initial t1", got)
	}
	t2 := &fakeTuner{}
	if _, err := sup.SwapTuner(t2); err != nil {
		t.Fatalf("SwapTuner: %v", err)
	}
	if got := sup.currentTuner(); got != t2 {
		t.Errorf("currentTuner after swap = %v, want t2", got)
	}
}

func TestSupervisorSwapTunerRejectsNil(t *testing.T) {
	bus := events.NewBus(4)
	defer bus.Close()
	sup, err := New(Options{Bus: bus, Tuner: &fakeTuner{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sup.SwapTuner(nil); err == nil {
		t.Error("SwapTuner(nil): want error, got nil")
	}
}

// TestSupervisorSwapTunerCancelsInFlightRetune asserts that armed
// retune channels are released when the tuner swaps, so the hunt
// loop drops out of its current dwell and re-hunts using the fresh
// handle instead of running a hunt against the dead one.
func TestSupervisorSwapTunerCancelsInFlightRetune(t *testing.T) {
	bus := events.NewBus(4)
	defer bus.Close()
	sup, err := New(Options{
		Bus:     bus,
		Tuner:   &fakeTuner{},
		Systems: []trunking.System{{Name: "S", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{1}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	cancelled := make(chan struct{})
	sup.armRetune("S", func() { close(cancelled) })

	if _, err := sup.SwapTuner(&fakeTuner{}); err != nil {
		t.Fatalf("SwapTuner: %v", err)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("in-flight retune was not cancelled by SwapTuner")
	}
}

func TestSupervisorRunReturnsCtxErr(t *testing.T) {
	bus := events.NewBus(4)
	defer bus.Close()
	sup, err := New(Options{Bus: bus, Tuner: &fakeTuner{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got := sup.Run(ctx)
	if got != context.DeadlineExceeded {
		t.Errorf("Run() = %v, want context.DeadlineExceeded", got)
	}
}

// fakeIQHealth is a stub IQHealthProvider for the markFailed enrichment
// tests. When ok is false it models a decoder that saw no IQ for the
// system, so the supervisor must fall back to noIQDiagnosis.
type fakeIQHealth struct {
	diag trunking.HuntDiagnostics
	ok   bool
}

func (f fakeIQHealth) IQHealth(string) (trunking.HuntDiagnostics, bool) {
	return f.diag, f.ok
}

// TestMarkFailedAttachesDiagnostics: a wired provider's snapshot rides
// along on the cchunt.failed event.
func TestMarkFailedAttachesDiagnostics(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sup, err := New(Options{
		Bus:     bus,
		Tuner:   &fakeTuner{},
		Systems: []trunking.System{{Name: "R", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{1}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := trunking.HuntDiagnostics{
		IQObserved: true, IQSamples: 4096, IQPowerDbFS: -42,
		PipelineActive: true, Diagnosis: "signal present but no control-channel lock — verify the control-channel",
	}
	sup.SetIQHealthProvider(fakeIQHealth{diag: want, ok: true})

	sub := bus.Subscribe()
	defer sub.Close()
	sup.markFailed("R")

	select {
	case ev := <-sub.C:
		f, ok := ev.Payload.(trunking.HuntFailed)
		if !ok {
			t.Fatalf("payload type = %T, want HuntFailed", ev.Payload)
		}
		if f.Diagnostics != want {
			t.Errorf("Diagnostics = %+v, want %+v", f.Diagnostics, want)
		}
	case <-time.After(time.Second):
		t.Fatal("never saw cchunt.failed event")
	}
}

// TestMarkFailedNoIQDiagnosis: a provider reporting no observations
// (ok=false) means the SDR likely isn't streaming — the supervisor
// substitutes noIQDiagnosis.
func TestMarkFailedNoIQDiagnosis(t *testing.T) {
	got := diagnoseFailure(fakeIQHealth{ok: false}, "R")
	if got.Diagnosis != noIQDiagnosis {
		t.Errorf("Diagnosis = %q, want noIQDiagnosis", got.Diagnosis)
	}
	if got.IQObserved {
		t.Errorf("IQObserved = true, want false when no IQ seen")
	}
}

// TestMarkFailedNoProvider: with no provider wired (the default) the
// event still publishes with an empty diagnosis — no panic, no change
// for existing consumers.
func TestMarkFailedNoProvider(t *testing.T) {
	got := diagnoseFailure(nil, "R")
	if got != (trunking.HuntDiagnostics{}) {
		t.Errorf("diagnoseFailure(nil) = %+v, want zero value", got)
	}
}

// fakeHealth is a CCHealthProvider (and IQHealthProvider) test double so the
// snapshot-enrichment path can be exercised without a real decoder.
type fakeHealth struct {
	quality  string
	offset   int32
	rate     float64
	attempts int64
	ok       bool
	dbfs     float64
	signalOK bool
}

func (f fakeHealth) IQHealth(string) (trunking.HuntDiagnostics, bool) {
	return trunking.HuntDiagnostics{}, false
}
func (f fakeHealth) DecodeHealth(string) (string, int32, float64, int64, bool) {
	return f.quality, f.offset, f.rate, f.attempts, f.ok
}
func (f fakeHealth) SignalDbFS(string) (float64, bool) {
	return f.dbfs, f.signalOK
}

// TestSupervisorSnapshotCarriesDecodeHealth pins the live signal-quality wiring:
// Snapshot enriches each system with the CCHealthProvider's decode quality +
// carrier offset, and leaves the fields clear when the provider reports nothing.
func TestSupervisorSnapshotCarriesDecodeHealth(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sup, err := New(Options{
		Bus:            bus,
		Tuner:          &fakeTuner{},
		Systems:        []trunking.System{{Name: "Demo", Protocol: trunking.ProtocolTETRA, ControlChannels: []uint32{467_912_500}}},
		Dwell:          50 * time.Millisecond,
		InitialBackoff: 50 * time.Millisecond,
		MaxBackoff:     200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	// No provider → no decode-health fields.
	if snap := sup.Snapshot(); len(snap) != 1 || snap[0].HasDecodeHealth {
		t.Fatalf("expected one system with no decode health, got %+v", snap)
	}

	// A provider reporting quality + signal must surface both on the snapshot.
	sup.SetIQHealthProvider(fakeHealth{quality: "marginal", offset: -958, rate: 3.4, attempts: 1200, ok: true, dbfs: -42.3, signalOK: true})
	snap := sup.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("systems = %d, want 1", len(snap))
	}
	if !snap[0].HasDecodeHealth || snap[0].DecodeQuality != "marginal" || snap[0].CarrierOffsetHz != -958 {
		t.Fatalf("decode health not surfaced: %+v", snap[0])
	}
	if snap[0].DecodeErrorRatePct != 3.4 || snap[0].DecodeErrorAttempts != 1200 {
		t.Fatalf("numeric decode health not surfaced: %+v", snap[0])
	}
	if !snap[0].HasSignal || snap[0].SignalDbFS != -42.3 {
		t.Fatalf("signal level not surfaced: %+v", snap[0])
	}

	// Signal level is reported independently of the decode-quality gate: a
	// freshly-locked system reads a dBFS level before enough frames decode to
	// bucket its error rate (DecodeHealth ok=false).
	sup.SetIQHealthProvider(fakeHealth{ok: false, dbfs: -55.0, signalOK: true})
	snap = sup.Snapshot()
	if snap[0].HasDecodeHealth {
		t.Fatalf("ok=false must leave decode health clear, got %+v", snap[0])
	}
	if snap[0].DecodeErrorRatePct != 0 || snap[0].DecodeErrorAttempts != 0 {
		t.Fatalf("ok=false must leave numeric decode health clear, got %+v", snap[0])
	}
	if !snap[0].HasSignal || snap[0].SignalDbFS != -55.0 {
		t.Fatalf("signal level must surface even without decode quality: %+v", snap[0])
	}

	// A provider reporting no signal leaves the signal fields clear.
	sup.SetIQHealthProvider(fakeHealth{ok: false, signalOK: false})
	if snap := sup.Snapshot(); snap[0].HasSignal {
		t.Fatalf("signalOK=false must leave signal level clear, got %+v", snap[0])
	}
}
