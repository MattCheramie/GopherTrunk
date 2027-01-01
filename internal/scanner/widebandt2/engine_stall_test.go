package widebandt2

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// stallDevice streams a chunk every `every` until `live` chunks are out (0 =
// for ever), then leaves the stream open and silent until its context ends:
// what #1613's wideband engine was reading from after its SDR's handle was
// closed under it.
type stallDevice struct {
	live  int
	every time.Duration
	ended atomic.Int32 // streams whose context ended
}

func (d *stallDevice) Info() sdr.Info             { return sdr.Info{Driver: "mock", Serial: "WB-STALL"} }
func (d *stallDevice) SetCenterFreq(uint32) error { return nil }
func (d *stallDevice) SetSampleRate(uint32) error { return nil }
func (d *stallDevice) SetGain(int) error          { return nil }
func (d *stallDevice) SetPPM(int) error           { return nil }
func (d *stallDevice) SetBiasTee(bool) error      { return nil }
func (d *stallDevice) Close() error               { return nil }
func (d *stallDevice) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	ch := make(chan []complex64)
	go func() {
		defer d.ended.Add(1)
		tick := time.NewTicker(d.every)
		defer tick.Stop()
		for sent := 0; d.live == 0 || sent < d.live; sent++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			select {
			case <-ctx.Done():
				return
			case ch <- make([]complex64, 2048):
			}
		}
		<-ctx.Done() // open, and silent
	}()
	return ch, nil
}

func stallEngine(t *testing.T, dev sdr.Device, stall time.Duration) *Engine {
	t.Helper()
	bus := events.NewBus(8)
	t.Cleanup(bus.Close)
	e, err := New(Options{
		Device: dev, Bus: bus,
		SampleRateHz: 2_400_000, CenterFreqHz: 453_500_000,
		Channels:           []ChannelConfig{{FrequencyHz: 453_125_000, SystemName: "x"}},
		Systems:            []trunking.System{t2System("x")},
		StreamStallTimeout: stall,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

// TestRunGivesUpAStreamThatStopsDelivering: Run waited on such a stream for as
// long as the daemon ran (#1613: 2 h 37 min and 9 h 11 min, until a manual
// restart each time). It has to come back with the error the daemon's retry
// loop reopens the SDR on, and take its stream down as it goes.
func TestRunGivesUpAStreamThatStopsDelivering(t *testing.T) {
	dev := &stallDevice{live: 5, every: time.Millisecond}
	e := stallEngine(t, dev, 200*time.Millisecond)
	if got := e.StreamStallTimeout(); got != 200*time.Millisecond {
		t.Fatalf("StreamStallTimeout() = %v", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- e.Run(ctx) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrIQStreamClosed) {
			t.Errorf("Run returned %v, which the retry loop does not reopen the SDR on (want ErrIQStreamClosed)", err)
		}
		if !errors.Is(err, ErrIQStreamStalled) {
			t.Errorf("Run returned %v, want it to name the stall (ErrIQStreamStalled)", err)
		}
		if ran := time.Since(started); ran < 200*time.Millisecond {
			t.Errorf("Run gave the stream up after %v, sooner than its timeout", ran)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run is still waiting on a stream that delivers nothing")
	}
	deadline := time.Now().Add(2 * time.Second)
	for dev.ended.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("Run returned and left its stream running")
		}
		time.Sleep(time.Millisecond)
	}
}

// TestRunKeepsAStreamThatDelivers: chunks far apart by an SDR's standards, but
// arriving, are not a stall.
func TestRunKeepsAStreamThatDelivers(t *testing.T) {
	dev := &stallDevice{every: 20 * time.Millisecond}
	e := stallEngine(t, dev, time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("Run ended on a stream that was delivering: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v on shutdown, want nil", err)
	}
}

// TestRunStallCheckCanBeTurnedOff: a negative timeout leaves Run waiting, as
// before.
func TestRunStallCheckCanBeTurnedOff(t *testing.T) {
	dev := &stallDevice{live: 2, every: time.Millisecond}
	e := stallEngine(t, dev, -1)
	if got := e.StreamStallTimeout(); got != 0 {
		t.Fatalf("StreamStallTimeout() = %v with the check off, want 0", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("Run ended with the stall check off: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run returned %v on shutdown, want nil", err)
	}
}

// TestStreamStallDefault: an engine built without the option has the check on.
func TestStreamStallDefault(t *testing.T) {
	e := stallEngine(t, &stallDevice{every: time.Millisecond}, 0)
	if got := e.StreamStallTimeout(); got != DefaultStreamStallTimeout {
		t.Errorf("StreamStallTimeout() = %v, want the default %v", got, DefaultStreamStallTimeout)
	}
}
