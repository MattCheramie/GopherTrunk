package widebandt2

import (
	"context"
	"errors"
	"math"
	"math/cmplx"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// toneChunks is seconds of a unit tone at toneHz (from the centre), cut into
// chunk-sample pieces.
func toneChunks(rate, toneHz, seconds float64, chunk int) [][]complex64 {
	n := int(rate * seconds)
	var out [][]complex64
	for i := 0; i < n; i += chunk {
		m := min(chunk, n-i)
		c := make([]complex64, m)
		for j := range c {
			ph := 2 * math.Pi * toneHz * float64(i+j) / rate
			c[j] = complex64(cmplx.Exp(complex(0, ph)))
		}
		out = append(out, c)
	}
	return out
}

// meanFreqHz is the average phase step of y, in Hz at rate.
func meanFreqHz(y []complex64, rate float64) float64 {
	var acc complex128
	for i := 1; i < len(y); i++ {
		acc += complex128(y[i]) * cmplx.Conj(complex128(y[i-1]))
	}
	return cmplx.Phase(acc) * rate / (2 * math.Pi)
}

func newSharedTestEngine(t *testing.T, strategy string, chunks [][]complex64, channels []ChannelConfig) (*Engine, *mockDevice) {
	t.Helper()
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	dev := newMockDevice(chunks)
	eng, err := New(Options{
		Device: dev, Bus: bus, SampleRateHz: 2_400_000, CenterFreqHz: 453_500_000,
		TunerStrategy: strategy, Channels: channels, AllowNoChannels: len(channels) == 0,
		Systems: []trunking.System{t2System("x")}, Serial: "SHARED1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng, dev
}

// A shared tap on the overlap-save bank brings a tone at its offset to DC
// (plus the tone's own offset) at exactly 48 kHz, in whole 20 ms blocks,
// beside the engine's own channel; Close removes it from the bank.
func TestEngineSharedTapDeliversToneAtOffset(t *testing.T) {
	const tapOffset, toneOff = 312_500.0, 1_000.0
	// The mock device hands the whole stream over at once, so the pump can
	// finish before the reader below is scheduled at all (it does on one
	// core). The stream is shorter than the tap's buffer so that costs
	// nothing: any drop here is the tap's fault, not the scheduler's.
	const seconds = 0.3
	if blocks, depth := int(seconds*50), sharedTapDepth(50); blocks >= depth {
		t.Fatalf("stream of %d blocks does not fit the tap's %d-block buffer", blocks, depth)
	}
	chunks := toneChunks(2_400_000, tapOffset+toneOff, seconds, 16384)
	for _, channels := range [][]ChannelConfig{
		{{FrequencyHz: 453_125_000, SystemName: "x"}},
		nil, // channel-less (voice-only) engine: the bank runs only for the shared tap
	} {
		eng, _ := newSharedTestEngine(t, "ols", chunks, channels)
		if !eng.SharedTapsAvailable() {
			t.Fatalf("ols engine has no shared taps (strategy %s)", eng.strategyTag)
		}
		bank := eng.bank.(*tuner.OverlapSaveBank)
		before := bank.TapCount()
		if r, err := eng.SharedTapRateHz(48000); err != nil || r != 48000 {
			t.Fatalf("SharedTapRateHz = %v, %v", r, err)
		}
		if err := eng.PrepareSharedTaps(0); err != nil {
			t.Fatalf("PrepareSharedTaps: %v", err)
		}
		tap, err := eng.OpenSharedTap(tapOffset, 48000)
		if err != nil {
			t.Fatal(err)
		}
		if bank.TapCount() != before+1 || tap.RateHz() != 48000 {
			t.Fatalf("TapCount %d (was %d), rate %v", bank.TapCount(), before, tap.RateHz())
		}
		var got []complex64
		done := make(chan struct{})
		go func() {
			defer close(done)
			for b := range tap.C() {
				if len(b)%960 != 0 {
					t.Errorf("delivery of %d samples is not whole 20 ms blocks", len(b))
				}
				got = append(got, b...)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := eng.Run(ctx); err != nil && !errors.Is(err, ErrIQStreamClosed) {
			t.Fatal(err)
		}
		cancel()
		tap.Close()
		<-done
		if bank.TapCount() != before {
			t.Errorf("TapCount %d after Close, want %d", bank.TapCount(), before)
		}
		tap.Close() // idempotent
		if want := int(seconds*50) * 960; len(got) < want-2*960 {
			t.Fatalf("channels %d: shared tap delivered %d samples, want about %d", len(channels), len(got), want)
		}
		if tap.Dropped() != 0 {
			t.Errorf("dropped %d with a reading consumer", tap.Dropped())
		}
		// Skip the first block (filter start-up from a zero history).
		f := meanFreqHz(got[960:], 48000)
		t.Logf("channels %d: %d samples, tone at %.3f Hz (want %.0f)", len(channels), len(got), f, toneOff)
		if math.Abs(f-toneOff) > 0.5 {
			t.Errorf("channels %d: tone at %.3f Hz in the shared tap, want %.0f", len(channels), f, toneOff)
		}
	}
}

// A consumer that stops reading costs drops, never a blocked pump: the
// engine still runs its whole input and counts what it could not deliver.
func TestEngineSharedTapDropsWhenConsumerStalls(t *testing.T) {
	chunks := toneChunks(2_400_000, 100_000, 1.0, 16384)
	eng, _ := newSharedTestEngine(t, "ols", chunks, []ChannelConfig{{FrequencyHz: 453_125_000, SystemName: "x"}})
	tap, err := eng.OpenSharedTap(100_000, 48000)
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := eng.Run(ctx); err != nil && !errors.Is(err, ErrIQStreamClosed) {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("the pump blocked on a stalled shared tap")
	}
	depth := cap(tap.c)
	if depth != 20 {
		t.Errorf("channel depth %d, want 20 (400 ms of 20 ms blocks)", depth)
	}
	if tap.Dropped() == 0 || len(tap.c) != depth {
		t.Errorf("stalled consumer: %d queued of %d, %d dropped", len(tap.c), depth, tap.Dropped())
	}
}

// Only the overlap-save bank offers shared taps.
func TestEngineSharedTapNeedsOverlapSave(t *testing.T) {
	for _, s := range []string{"ddc", "polyphase", "auto"} {
		eng, _ := newSharedTestEngine(t, s, nil, []ChannelConfig{{FrequencyHz: 453_125_000, SystemName: "x"}})
		if eng.SharedTapsAvailable() {
			t.Errorf("%s: SharedTapsAvailable", s)
		}
		if _, err := eng.OpenSharedTap(0, 48000); !errors.Is(err, ErrNoSharedTaps) {
			t.Errorf("%s: OpenSharedTap: %v, want ErrNoSharedTaps", s, err)
		}
		if _, err := eng.SharedTapRateHz(48000); !errors.Is(err, ErrNoSharedTaps) {
			t.Errorf("%s: SharedTapRateHz: %v, want ErrNoSharedTaps", s, err)
		}
		if err := eng.PrepareSharedTaps(48000); !errors.Is(err, ErrNoSharedTaps) {
			t.Errorf("%s: PrepareSharedTaps: %v, want ErrNoSharedTaps", s, err)
		}
	}
	// An ols request that falls back to DDC (2.4002 MS/s does not divide
	// into blocks) has none either.
	bus := events.NewBus(8)
	defer bus.Close()
	eng, err := New(Options{
		Device: newMockDevice(nil), Bus: bus, SampleRateHz: 2_400_200, CenterFreqHz: 453_500_000,
		TunerStrategy: "ols", Channels: []ChannelConfig{{FrequencyHz: 453_125_000, SystemName: "x"}},
		Systems: []trunking.System{t2System("x")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if eng.SharedTapsAvailable() {
		t.Error("an ols request that fell back to DDC offers shared taps")
	}
}

// fedDevice is a mockDevice whose stream is whatever the test sends on feed,
// one chunk at a time, so a test can act between chunks.
type fedDevice struct {
	*mockDevice
	feed chan []complex64
}

func (d *fedDevice) StreamIQ(context.Context) (<-chan []complex64, error) { return d.feed, nil }

// A hunt that borrows the SDR suspends the engine, and a shared tap open
// across it gets no IQ for that stretch. The tap reports the chunks the
// engine skipped as missed (the voice tap counts them as the call's IQ loss),
// a tap opened afterwards reports none, and nothing counts as dropped.
func TestEngineSharedTapCountsChunksSkippedWhileSuspended(t *testing.T) {
	const chunk = 48_000 // 20 ms at 2.4 MS/s: one bank block per chunk
	chunks := toneChunks(2_400_000, 100_000, 22*0.02, chunk)
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	dev := &fedDevice{mockDevice: newMockDevice(nil), feed: make(chan []complex64)}
	eng, err := New(Options{
		Device: dev, Bus: bus, SampleRateHz: 2_400_000, CenterFreqHz: 453_500_000,
		TunerStrategy: "ols", AllowNoChannels: true,
		Systems: []trunking.System{t2System("x")}, Serial: "SHARED-SUSPEND",
	})
	if err != nil {
		t.Fatal(err)
	}
	tap, err := eng.OpenSharedTap(100_000, 48_000)
	if err != nil {
		t.Fatal(err)
	}
	defer tap.Close()
	var got atomic.Int64
	go func() {
		for b := range tap.C() {
			got.Add(int64(len(b)))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- eng.Run(ctx) }()

	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for !cond() {
			if ctx.Err() != nil {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(time.Millisecond)
		}
	}
	send := func(cs [][]complex64) {
		for _, c := range cs {
			dev.feed <- c
		}
	}

	send(chunks[:10])
	waitFor("the first 10 blocks", func() bool { return got.Load() >= 10*960 })
	eng.Suspend()
	send(chunks[10:17])
	waitFor("7 chunks skipped", func() bool { return eng.suspendedChunks.Load() == 7 })
	eng.Resume()
	late, err := eng.OpenSharedTap(-200_000, 48_000)
	if err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	go func() {
		for range late.C() {
		}
	}()
	send(chunks[17:])
	close(dev.feed)
	if err := <-runErr; err != nil && !errors.Is(err, ErrIQStreamClosed) {
		t.Fatal(err)
	}
	if m := tap.Missed(); m != 7 {
		t.Errorf("tap open across the suspend: missed %d chunks, want 7", m)
	}
	if m := late.Missed(); m != 0 {
		t.Errorf("tap opened after the suspend: missed %d chunks, want 0", m)
	}
	if d := tap.Dropped(); d != 0 {
		t.Errorf("dropped %d deliveries with a reading consumer", d)
	}
	waitFor("the last 5 blocks", func() bool { return got.Load() >= 15*960 })
	if n := got.Load(); n != 15*960 {
		t.Errorf("tap delivered %d samples, want %d (15 blocks: none while suspended)", n, 15*960)
	}
}
