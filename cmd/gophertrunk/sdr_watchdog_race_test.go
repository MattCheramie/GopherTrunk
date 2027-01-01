package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/widebandt2"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestWatchdogLeavesARecoveredWidebandSDRAlone is #1613 end to end. The
// reporter's wideband Airspy left the bus for six seconds:
//
//	02:40:32.594 WARN daemon: widebandt2: IQ stream died; retrying attempt=1
//	02:40:34.546 WARN sdr: watchdog: device missing from USB enumerate
//	02:40:40.598 INFO daemon: widebandt2: SDR reacquired
//	02:40:40.598 INFO widebandt2: starting
//	02:41:03.597 INFO sdr: watchdog: device reappeared; reacquiring
//	02:41:03.601 INFO sdr: reacquired
//
// and nothing more from that SDR for 2 h 37 min. The engine's retry loop had
// recovered it; the watchdog, which had seen the serial missing on one tick
// and found it back on the next, reopened it again. That closed the handle
// the engine was streaming from, and an Airspy handle closed under a stream
// left the stream's channel open and silent, so the engine waited on it with
// no error to retry on.
//
// The SDR here closes the way that Airspy driver did, so on the old watchdog
// this test ends the way the report does: no IQ after the second tick.
func TestWatchdogLeavesARecoveredWidebandSDRAlone(t *testing.T) {
	// Room for the reopen attempts that find the SDR still off the bus.
	backoffs := make([]time.Duration, 16)
	for i := range backoffs {
		backoffs[i] = 10 * time.Millisecond
	}
	shortRetryBackoffs(t, backoffs...)
	const serial, center, watched = "WD-RACE-WB", 856_750_000, 856_437_500

	drv := &dropSDRDriver{name: "fake-watchdog-race-wideband", serial: serial, closeHangsStream: true}
	sdr.Register(drv)
	log := slog.New(slog.DiscardHandler)
	pool := sdr.NewPool(log)
	if err := pool.Open(2_400_000, []sdr.Hint{{Serial: serial, Role: sdr.RoleWideband}}); err != nil {
		t.Fatalf("pool.Open: %v", err)
	}
	defer pool.Close()
	entry := pool.FindBySerial(serial)
	if entry == nil {
		t.Fatal("the wideband SDR is not in the pool")
	}
	br := iqtap.New(entry.Device, 0, log)
	bus := events.NewBus(8)
	defer bus.Close()
	eng, err := widebandt2.New(widebandt2.Options{
		Log: log, Bus: bus, Device: br, Serial: serial,
		SampleRateHz: 2_400_000, CenterFreqHz: center,
		Channels: []widebandt2.ChannelConfig{{FrequencyHz: watched, SystemName: "wbsys"}},
		Systems:  []trunking.System{{Name: "wbsys", Protocol: trunking.ProtocolDMRTier2}},
	})
	if err != nil {
		t.Fatalf("widebandt2.New: %v", err)
	}
	tap, unsub, ok := eng.SubscribeChannelIQ(watched)
	if !ok {
		t.Fatalf("no channel tap at %d Hz", watched)
	}
	defer unsub()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &Daemon{log: log, bus: bus, pool: pool, iqBrokers: map[string]*iqtap.Broker{serial: br}, cancel: cancel}
	d.followPoolReacquires()
	watchdog := pool.NewWatchdog(2_400_000)
	done := make(chan error, 1)
	go func() { done <- d.runWidebandWithRetry(ctx, eng) }()

	first := drv.device(0)
	eventually(t, "the engine to stream the SDR", func() bool { return first.streamCount() > 0 })
	waitForChannelIQ(t, tap, 1, "before the drop")

	// The SDR leaves the bus, and a watchdog tick falls while it is gone.
	drv.absent.Store(1 << 20)
	first.drop()
	watchdog.Tick()

	// It re-enumerates; the engine's retry loop reopens it and decodes again.
	drv.absent.Store(0)
	eventually(t, "the retry loop to reopen the SDR", func() bool { return drv.device(1) != nil })
	second := drv.device(1)
	eventually(t, "the engine to stream the reopened SDR", func() bool { return second.streamCount() > 0 })
	waitForChannelIQ(t, tap, 1, "after the retry loop reopened the SDR")

	// The watchdog's next tick finds the serial back.
	watchdog.Tick()

	if third := drv.device(2); third != nil {
		t.Error("the watchdog reopened an SDR its consumer had already recovered")
	}
	// IQ already on its way to the tap when the tick ran is not evidence:
	// ask for more than the queues between the SDR and the tap can hold.
	waitForChannelIQ(t, tap, 40, "after the watchdog's tick: the engine is waiting on a stream that will never deliver")

	select {
	case err := <-done:
		t.Fatalf("the wideband loop ended: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("the loop returned %v on shutdown", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wideband loop did not stop on shutdown")
	}
}

// waitForChannelIQ empties what the tap has queued, then waits for n more
// chunks.
func waitForChannelIQ(t *testing.T, tap <-chan []complex64, n int, when string) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-tap:
		default:
			drained = true
		}
	}
	deadline := time.After(5 * time.Second)
	for got := 0; got < n; got++ {
		select {
		case <-tap:
		case <-deadline:
			t.Fatalf("the channel received %d of %d chunks of IQ %s", got, n, when)
		}
	}
}

// TestWatchdogReopenReachesTheBroker: an SDR nobody is streaming drops and
// comes back, and the watchdog reopens it, which is its job. Whatever streams
// that SDR next goes through its IQ broker, and the broker still wrapped the
// handle the watchdog had just closed: every later stream failed on a closed
// device until something else happened to reopen it (#1613).
func TestWatchdogReopenReachesTheBroker(t *testing.T) {
	const serial = "WD-IDLE-BROKER"
	drv := &dropSDRDriver{name: "fake-watchdog-idle-broker", serial: serial}
	sdr.Register(drv)
	log := slog.New(slog.DiscardHandler)
	pool := sdr.NewPool(log)
	if err := pool.Open(2_400_000, []sdr.Hint{{Serial: serial, Role: sdr.RoleDedicated}}); err != nil {
		t.Fatalf("pool.Open: %v", err)
	}
	defer pool.Close()
	entry := pool.FindBySerial(serial)
	if entry == nil {
		t.Fatal("the SDR is not in the pool")
	}
	br := iqtap.New(entry.Device, 0, log)
	d := &Daemon{log: log, pool: pool, iqBrokers: map[string]*iqtap.Broker{serial: br}}
	d.followPoolReacquires()
	watchdog := pool.NewWatchdog(2_400_000)

	drv.absent.Store(1 << 20)
	drv.device(0).drop()
	watchdog.Tick()
	drv.absent.Store(0)
	watchdog.Tick()

	reopened := drv.device(1)
	if reopened == nil {
		t.Fatal("the watchdog did not reopen an idle SDR that came back")
	}
	if br.Inner() != sdr.Device(reopened) {
		t.Fatal("the broker still wraps the handle the watchdog closed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := br.StreamIQ(ctx)
	if err != nil {
		t.Fatalf("StreamIQ through the broker after the watchdog's reopen: %v", err)
	}
	select {
	case _, ok := <-stream:
		if !ok {
			t.Fatal("the stream ended at once")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no IQ through the broker after the watchdog's reopen")
	}
}

// wbStallRig is one wideband engine on a fake SDR under runWidebandWithRetry.
func wbStallRig(t *testing.T, drv *dropSDRDriver, stall time.Duration) (d *Daemon, tap <-chan []complex64, done chan error, cancel context.CancelFunc) {
	t.Helper()
	const center, watched = 856_750_000, 856_437_500
	sdr.Register(drv)
	log := slog.New(slog.DiscardHandler)
	pool := sdr.NewPool(log)
	if err := pool.Open(2_400_000, []sdr.Hint{{Serial: drv.serial, Role: sdr.RoleWideband}}); err != nil {
		t.Fatalf("pool.Open: %v", err)
	}
	t.Cleanup(func() { pool.Close() })
	entry := pool.FindBySerial(drv.serial)
	if entry == nil {
		t.Fatal("the wideband SDR is not in the pool")
	}
	br := iqtap.New(entry.Device, 0, log)
	bus := events.NewBus(8)
	t.Cleanup(bus.Close)
	eng, err := widebandt2.New(widebandt2.Options{
		Log: log, Bus: bus, Device: br, Serial: drv.serial,
		SampleRateHz: 2_400_000, CenterFreqHz: center,
		Channels:           []widebandt2.ChannelConfig{{FrequencyHz: watched, SystemName: "wbsys"}},
		Systems:            []trunking.System{{Name: "wbsys", Protocol: trunking.ProtocolDMRTier2}},
		StreamStallTimeout: stall,
	})
	if err != nil {
		t.Fatalf("widebandt2.New: %v", err)
	}
	tapCh, unsub, ok := eng.SubscribeChannelIQ(watched)
	if !ok {
		t.Fatalf("no channel tap at %d Hz", watched)
	}
	t.Cleanup(func() { unsub() })
	ctx, cancelCtx := context.WithCancel(context.Background())
	t.Cleanup(cancelCtx)
	d = &Daemon{log: log, bus: bus, pool: pool, iqBrokers: map[string]*iqtap.Broker{drv.serial: br}, cancel: cancelCtx}
	d.followPoolReacquires()
	done = make(chan error, 1)
	go func() { done <- d.runWidebandWithRetry(ctx, eng) }()
	return d, tapCh, done, cancelCtx
}

// TestRunWidebandWithRetry_ReopensAnSDRWhoseStreamStopsDelivering: the
// backstop behind the two fixes above. Whatever leaves a wideband stream open
// and silent, the engine gives the stream up, the loop reopens the SDR, and
// decoding resumes. Before, nothing in the daemon noticed (#1613).
func TestRunWidebandWithRetry_ReopensAnSDRWhoseStreamStopsDelivering(t *testing.T) {
	shortRetryBackoffs(t, 5*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond)
	// Close does not end this SDR's streams, so a stream of the first handle
	// can only end by the engine ending it.
	drv := &dropSDRDriver{name: "fake-wideband-stall", serial: "WB-STALL-1", closeHangsStream: true}
	d, tap, done, _ := wbStallRig(t, drv, 200*time.Millisecond)

	first := drv.device(0)
	eventually(t, "the engine to stream the SDR", func() bool { return first.streamCount() > 0 })
	waitForChannelIQ(t, tap, 1, "before the stall")

	first.stall()

	eventually(t, "the loop to reopen the SDR", func() bool { return drv.device(1) != nil })
	second := drv.device(1)
	eventually(t, "the engine to stream the reopened SDR", func() bool { return second.streamCount() > 0 })
	waitForChannelIQ(t, tap, 20, "after the SDR was reopened")
	eventually(t, "the engine to end the stream it gave up", func() bool { return first.ended.Load() == 1 })

	select {
	case err := <-done:
		t.Fatalf("the wideband loop ended: %v", err)
	default:
	}
	if fatal := d.takeFatal(); fatal != nil {
		t.Errorf("recordFatal fired although the SDR came back: %v", fatal)
	}
}

// TestRunWidebandWithRetry_FatalWhenEveryReopenedStreamStalls: an SDR whose
// stream stalls again after every reopen is not recovering. Each of its runs
// lasts as long as the stall timeout, which is longer than the run the loop
// takes for "made progress", so the time spent waiting on the silent stream
// must not count: the budget has to run out and the daemon exit for its
// supervisor, as it does for an SDR that never comes back.
func TestRunWidebandWithRetry_FatalWhenEveryReopenedStreamStalls(t *testing.T) {
	shortRetryBackoffs(t, 5*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond)
	oldProgress := ccDecoderHealthyProgressDuration
	ccDecoderHealthyProgressDuration = 250 * time.Millisecond
	t.Cleanup(func() { ccDecoderHealthyProgressDuration = oldProgress })

	drv := &dropSDRDriver{name: "fake-wideband-stall-always", serial: "WB-STALL-2", stallAfter: 3}
	d, _, done, _ := wbStallRig(t, drv, 300*time.Millisecond)

	select {
	case err := <-done:
		if !errors.Is(err, widebandt2.ErrIQStreamStalled) {
			t.Errorf("the loop ended with %v, want the stall named", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the loop is still reopening an SDR whose every stream stalls")
	}
	if d.takeFatal() == nil {
		t.Error("the loop ended without a fatal: nothing restarts the daemon")
	}
}
