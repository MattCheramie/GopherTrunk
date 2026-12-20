package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// The single-channel decoders (APRS, AIS, paging, ADS-B, MDC1200, ...) retried
// tune, open and decode for ever on the SDR handle they started with. After a
// USB drop that handle can never stream again, so they retried on a dead
// device until the daemon was restarted, while the control and wideband SDRs
// on the same daemon came back (#345, #1487). These tests drop the SDR under
// runSingleChannelDecoder and require IQ to reach the decoder from the
// reopened device.

const reopenTestFreqHz = 144_390_000

// reopenRig is one SDR in a real sdr.Pool behind the daemon's broker, as the
// daemon builds it for a single-channel decoder section.
type reopenRig struct {
	d   *Daemon
	drv *dropSDRDriver
	br  *iqtap.Broker
}

func newReopenRig(t *testing.T, driverName, serial string, hint sdr.Hint) *reopenRig {
	t.Helper()
	drv := &dropSDRDriver{name: driverName, serial: serial}
	sdr.Register(drv)
	log := slog.New(slog.DiscardHandler)
	pool := sdr.NewPool(log)
	hint.Serial = serial
	if err := pool.OpenWith(sdr.PoolOpenOptions{SampleRateHz: 2_400_000, Hints: []sdr.Hint{hint}, Strict: true}); err != nil {
		t.Fatalf("pool.OpenWith: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	entry := pool.FindBySerial(serial)
	if entry == nil {
		t.Fatal("the SDR is not in the pool")
	}
	br := iqtap.New(entry.Device, 0, log)
	br.Seed(0, 2_400_000)
	d := &Daemon{
		log:            log,
		pool:           pool,
		iqPrimary:      map[string]bool{},
		scannerBrokers: map[string]*iqtap.Broker{},
		iqBrokers:      map[string]*iqtap.Broker{serial: br},
	}
	d.cfg.SDR.SampleRate = 2_400_000
	return &reopenRig{d: d, drv: drv, br: br}
}

// counter is a decode func that counts the chunks it receives, and whether a
// pass ended (its input closed).
type counter struct {
	chunks atomic.Int64
	passes atomic.Int32
	// stopAfterFirst makes the first pass return an error after one chunk,
	// as a decoder that gives up for its own reason does.
	stopAfterFirst bool
}

func (c *counter) decode(ctx context.Context, in <-chan []complex64) error {
	pass := c.passes.Add(1)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-in:
			if !ok {
				return nil
			}
			c.chunks.Add(1)
			if c.stopAfterFirst && pass == 1 {
				return errors.New("decoder gave up")
			}
		}
	}
}

func (r *reopenRig) run(t *testing.T, name string, c *counter) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.d.runSingleChannelDecoder(ctx, name, r.drv.serial, reopenTestFreqHz, nil, c.decode)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("%s did not stop", name)
		}
	})
}

// awaitIQFrom waits until dev streams and the decoder has received IQ from
// it: chunks counted after dev's stream opened. The device it replaced was
// dropped first, so nothing it sent can arrive after that.
func awaitIQFrom(t *testing.T, what string, dev func() *dropSDRDevice, c *counter) {
	t.Helper()
	eventually(t, what+": the reopened SDR to stream", func() bool {
		d := dev()
		return d != nil && d.streamCount() > 0
	})
	base := c.chunks.Load()
	eventually(t, what+": IQ from the reopened SDR to reach the decoder", func() bool {
		return c.chunks.Load() > base
	})
}

// TestSingleChannelDecoderReopensItsSDRAfterAUSBDrop: the dongle leaves the
// bus and is not back for the first two re-enumerations. The decoder must
// reopen it once it is, tune it and receive its IQ. On the old code the
// decoder re-tuned and re-streamed the dropped handle for ever.
func TestSingleChannelDecoderReopensItsSDRAfterAUSBDrop(t *testing.T) {
	withFastRetryBackoff(t)
	r := newReopenRig(t, "fake-drop-single-channel", "DROP-SC", sdr.Hint{Dedicated: true})
	c := &counter{}
	r.run(t, "aprs", c)

	first := r.drv.device(0)
	eventually(t, "IQ before the drop", func() bool { return c.chunks.Load() > 0 })

	r.drv.absent.Store(2)
	first.drop()

	awaitIQFrom(t, "after the drop", func() *dropSDRDevice { return r.drv.device(1) }, c)
	if !r.drv.device(1).tunedTo(reopenTestFreqHz) {
		t.Fatal("the reopened SDR was not tuned to the channel")
	}
	if r.br.Inner() != sdr.Device(r.drv.device(1)) {
		t.Fatal("the broker still wraps the dropped handle")
	}
	time.Sleep(50 * time.Millisecond)
	if r.drv.device(2) != nil {
		t.Fatal("the SDR was reopened more than once for one drop")
	}
}

// TestSingleChannelDecodersOnOneSDRShareOneReopen: two decoders on one
// dedicated dongle, the first driving the stream and the second subscribed
// to it. One drop reopens the SDR once, and both receive IQ again.
func TestSingleChannelDecodersOnOneSDRShareOneReopen(t *testing.T) {
	withFastRetryBackoff(t)
	r := newReopenRig(t, "fake-drop-single-channel-shared", "DROP-SC-SHARED", sdr.Hint{Dedicated: true})
	a, b := &counter{}, &counter{}
	r.run(t, "pocsag", a)
	eventually(t, "the first decoder to receive IQ", func() bool { return a.chunks.Load() > 0 })
	r.run(t, "flex", b)
	eventually(t, "the second decoder to receive IQ", func() bool { return b.chunks.Load() > 0 })

	r.drv.device(0).drop()

	second := func() *dropSDRDevice { return r.drv.device(1) }
	awaitIQFrom(t, "first decoder", second, a)
	awaitIQFrom(t, "second decoder", second, b)
	time.Sleep(50 * time.Millisecond)
	if r.drv.device(2) != nil {
		t.Fatal("two decoders on one SDR reopened it twice for one drop")
	}
}

// TestSingleChannelDecoderReopensAfterTunesKeepFailing: the handle dies while
// the decoder is between passes (it stopped for its own reason), so no stream
// end shows the drop and every tune fails. After singleChannelReopenAfter
// failures in a row the decoder reopens the SDR. On the old code it retried
// SetCenterFreq on the dead handle for ever.
func TestSingleChannelDecoderReopensAfterTunesKeepFailing(t *testing.T) {
	r := newReopenRig(t, "fake-drop-single-channel-tune", "DROP-SC-TUNE", sdr.Hint{Dedicated: true})
	// The first backoff is taken right after the first pass ended and its
	// stream was found still alive: that is when the dongle goes.
	var once sync.Once
	old := singleChannelRetryBackoff
	singleChannelRetryBackoff = func(int) time.Duration {
		once.Do(func() { _ = r.drv.device(0).Close() })
		return time.Millisecond
	}
	t.Cleanup(func() { singleChannelRetryBackoff = old })

	c := &counter{stopAfterFirst: true}
	r.run(t, "ais", c)

	awaitIQFrom(t, "after the tunes failed", func() *dropSDRDevice { return r.drv.device(1) }, c)
	if !r.drv.device(1).tunedTo(reopenTestFreqHz) {
		t.Fatal("the reopened SDR was not tuned to the channel")
	}
}

// TestSingleChannelDecoderKeepsItsSDROnAShortTuneStall is the #1184 guard: a
// control-pipe stall that fails the first tunes and then clears is recovered
// on the same handle. Reopening the dongle for it would put a USB reset into
// every start-up that met one.
func TestSingleChannelDecoderKeepsItsSDROnAShortTuneStall(t *testing.T) {
	withFastRetryBackoff(t)
	r := newReopenRig(t, "fake-drop-single-channel-stall", "DROP-SC-STALL", sdr.Hint{Dedicated: true})
	first := r.drv.device(0)
	first.mu.Lock()
	first.failTunes = singleChannelReopenAfter - 1
	first.mu.Unlock()
	c := &counter{}
	r.run(t, "fleetsync", c)

	eventually(t, "IQ after the stall cleared", func() bool { return c.chunks.Load() > 0 })
	if r.drv.device(1) != nil {
		t.Fatal("a tune stall that cleared on its own reopened the SDR")
	}
	if !first.tunedTo(reopenTestFreqHz) {
		t.Fatal("the SDR was not tuned once the stall cleared")
	}
}

// TestSingleChannelDecoderLeavesAnotherRolesSDRAlone: only a dongle the pool
// reserved for single-channel decoders (role: dedicated) is theirs to reopen.
// Any other role has an owner with its own reopen (the control and wideband
// retry loops, the voice pool), and two reopens of one handle would race.
func TestSingleChannelDecoderLeavesAnotherRolesSDRAlone(t *testing.T) {
	withFastRetryBackoff(t)
	r := newReopenRig(t, "fake-drop-single-channel-voice", "DROP-SC-VOICE", sdr.Hint{Role: sdr.RoleVoice})
	if e := r.d.pool.FindBySerial("DROP-SC-VOICE"); e == nil || e.Role != sdr.RoleVoice {
		t.Fatalf("test setup: the SDR did not open as role voice")
	}
	c := &counter{}
	r.run(t, "dsc", c)
	eventually(t, "IQ before the drop", func() bool { return c.chunks.Load() > 0 })

	r.drv.device(0).drop()
	time.Sleep(200 * time.Millisecond)
	if r.drv.device(1) != nil {
		t.Fatal("a single-channel decoder reopened an SDR another component owns")
	}
}
