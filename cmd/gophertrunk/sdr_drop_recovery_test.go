package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/motorola"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/ccdecoder"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/cchunt"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/widebandt2"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// dropSDRDevice is an SDR on a flaky USB port, as far as the daemon can see
// one (#1487): it streams until drop(), then its stream closes with the
// context still live, and once the pool has closed the handle every call on
// it fails the way a closed rtlsdr handle does.
type dropSDRDevice struct {
	info sdr.Info

	mu        sync.Mutex
	closed    bool
	failTunes int // SetCenterFreq calls still to fail, as a control-pipe stall does
	tuned     []uint32
	streams   int
	gone      chan struct{} // closed by drop() or Close(): ends every stream
	once      sync.Once

	// closeHangsStream makes Close under an open stream behave as the Airspy
	// driver's did before #1613: the stream stops delivering and its channel
	// is never closed. hung is closed when that happens.
	closeHangsStream bool
	hung             chan struct{}
	hungOnce         sync.Once
	// stallAfter, when positive, stalls each stream by itself after that
	// many chunks. ended counts the streams whose goroutine has returned.
	stallAfter int
	ended      atomic.Int32
}

func newDropSDRDevice(info sdr.Info) *dropSDRDevice {
	return &dropSDRDevice{info: info, gone: make(chan struct{}), hung: make(chan struct{})}
}

func (d *dropSDRDevice) Info() sdr.Info             { return d.info }
func (d *dropSDRDevice) SetSampleRate(uint32) error { return nil }
func (d *dropSDRDevice) SetGain(int) error          { return nil }
func (d *dropSDRDevice) SetPPM(int) error           { return nil }
func (d *dropSDRDevice) SetBiasTee(bool) error      { return nil }

func (d *dropSDRDevice) SetCenterFreq(hz uint32) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errors.New("rtlsdr: device closed")
	}
	if d.failTunes > 0 {
		d.failTunes--
		return errors.New("rtlsdr: control transfer: broken pipe")
	}
	d.tuned = append(d.tuned, hz)
	return nil
}

func (d *dropSDRDevice) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	if d.closeHangsStream {
		d.stall()
		return nil
	}
	d.drop()
	return nil
}

// stall leaves every open stream open and silent: a stream that neither ends
// nor delivers.
func (d *dropSDRDevice) stall() { d.hungOnce.Do(func() { close(d.hung) }) }

// drop pulls the device off the bus: every open stream ends.
func (d *dropSDRDevice) drop() { d.once.Do(func() { close(d.gone) }) }

func (d *dropSDRDevice) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, errors.New("usb: device disconnected")
	}
	d.streams++
	d.mu.Unlock()
	ch := make(chan []complex64)
	go func() {
		defer d.ended.Add(1)
		defer close(ch)
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for sent := 0; ; sent++ {
			if d.stallAfter > 0 && sent >= d.stallAfter {
				d.stall()
			}
			select {
			case <-ctx.Done():
				return
			case <-d.gone:
				return
			case <-d.hung:
				// Closed under the stream: nothing more is delivered and the
				// channel stays open until the consumer's own context ends.
				select {
				case <-ctx.Done():
				case <-d.gone:
				}
				return
			case <-tick.C:
				select {
				case ch <- make([]complex64, 2048):
				case <-ctx.Done():
					return
				case <-d.gone:
					return
				case <-d.hung:
				}
			}
		}
	}()
	return ch, nil
}

func (d *dropSDRDevice) tunedTo(hz uint32) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, f := range d.tuned {
		if f == hz {
			return true
		}
	}
	return false
}

func (d *dropSDRDevice) streamCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.streams
}

// dropSDRDriver hands out a fresh dropSDRDevice on every Open, and can report
// the dongle as absent for a number of enumerations: a device that has left
// the bus and not re-enumerated yet, which is what the first reopen attempt
// after a drop usually finds.
type dropSDRDriver struct {
	name, serial string
	absent       atomic.Int32 // enumerations that still find nothing
	// closeHangsStream and stallAfter are handed to every device Open makes.
	closeHangsStream bool
	stallAfter       int

	mu      sync.Mutex
	devices []*dropSDRDevice
}

func (r *dropSDRDriver) Name() string { return r.name }

func (r *dropSDRDriver) Enumerate() ([]sdr.Info, error) {
	if r.absent.Load() > 0 {
		r.absent.Add(-1)
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return []sdr.Info{{Driver: r.name, Index: len(r.devices), Serial: r.serial}}, nil
}

func (r *dropSDRDriver) Open(idx int) (sdr.Device, error) {
	d := newDropSDRDevice(sdr.Info{Driver: r.name, Index: idx, Serial: r.serial})
	d.closeHangsStream = r.closeHangsStream
	d.stallAfter = r.stallAfter
	r.mu.Lock()
	r.devices = append(r.devices, d)
	r.mu.Unlock()
	return d, nil
}

func (r *dropSDRDriver) device(i int) *dropSDRDevice {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.devices) {
		return nil
	}
	return r.devices[i]
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func shortRetryBackoffs(t *testing.T, backoffs ...time.Duration) {
	t.Helper()
	old := ccDecoderRetryBackoffs
	ccDecoderRetryBackoffs = backoffs
	t.Cleanup(func() { ccDecoderRetryBackoffs = old })
}

// TestRunWidebandWithRetry_RetriesAFailedReacquire is the first #1487
// regression. The reporter's wideband dongle dropped off USB, and the reopen
// one second later found it not yet re-enumerated:
//
//	WARN daemon: widebandt2: IQ stream died; retrying attempt=1 max_attempts=4
//	WARN daemon: widebandt2: SDR reacquire failed; will retry err="... not present after rtlsdr re-enumerate"
//	WARN daemon: component exited with error component=widebandt2-0 err="widebandt2: SetCenterFreq 856750000 Hz: rtlsdr: device closed"
//
// The loop went back into the engine after the FAILED reopen, the engine's
// tune on the closed handle returned an error the loop did not retry, and
// the daemon ran on for hours with no voice path while the dongle sat on the
// bus again. A failed reopen has to be retried within the budget.
func TestRunWidebandWithRetry_RetriesAFailedReacquire(t *testing.T) {
	shortRetryBackoffs(t, 5*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond)
	const serial, center = "DROP-WB", 856_750_000

	drv := &dropSDRDriver{name: "fake-drop-wideband", serial: serial}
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
		Log:          log,
		Bus:          bus,
		Device:       br,
		Serial:       serial,
		SampleRateHz: 2_400_000,
		CenterFreqHz: center,
		Channels:     []widebandt2.ChannelConfig{{FrequencyHz: 856_437_500, SystemName: "wbsys"}},
		Systems:      []trunking.System{{Name: "wbsys", Protocol: trunking.ProtocolDMRTier2}},
	})
	if err != nil {
		t.Fatalf("widebandt2.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &Daemon{
		log:       log,
		bus:       bus,
		pool:      pool,
		iqBrokers: map[string]*iqtap.Broker{serial: br},
		cancel:    cancel,
	}
	done := make(chan error, 1)
	go func() { done <- d.runWidebandWithRetry(ctx, eng) }()

	first := drv.device(0)
	eventually(t, "the engine to stream the SDR", func() bool { return first.streamCount() > 0 })

	// The dongle leaves the bus, and the first reopen attempt does not find it.
	drv.absent.Store(1)
	first.drop()

	eventually(t, "the SDR to be reopened on a later attempt", func() bool { return drv.device(1) != nil })
	second := drv.device(1)
	eventually(t, "the engine to tune and stream the reopened SDR", func() bool {
		return second.tunedTo(center) && second.streamCount() > 0
	})
	select {
	case err := <-done:
		t.Fatalf("the wideband loop ended (%v); the voice path is gone until a restart", err)
	case <-time.After(100 * time.Millisecond):
	}
	if fatal := d.takeFatal(); fatal != nil {
		t.Errorf("recordFatal fired although the SDR came back within the budget: %v", fatal)
	}
}

// TestRunWidebandWithRetry_RestartedEngineProcessesIQ: the test above only
// checks that the reopened SDR is tuned and streamed. With two or more
// channels the engine's tuner bank runs its taps on a worker pool, and Run
// closes that pool when it returns. The restarted Run then hung in its first
// bank.Process (the pool's barrier waits for workers that had exited): the
// SDR streamed, no channel received any IQ, and the daemon could not stop the
// component either (#1487, found by PR #1503).
func TestRunWidebandWithRetry_RestartedEngineProcessesIQ(t *testing.T) {
	if tuner.DefaultTapWorkers() < 2 {
		t.Skip("this host has too few CPUs for the tuner bank's worker pool")
	}
	shortRetryBackoffs(t, 5*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond)
	const serial, center = "DROP-WB-POOL", 856_750_000
	const watched = 856_437_500

	drv := &dropSDRDriver{name: "fake-drop-wideband-pool", serial: serial}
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
		TunerStrategy: "ddc", // two taps: the DDC bank starts its worker pool
		Channels: []widebandt2.ChannelConfig{
			{FrequencyHz: watched, SystemName: "wbsys"},
			{FrequencyHz: 857_062_500, SystemName: "wbsys"},
		},
		Systems: []trunking.System{{Name: "wbsys", Protocol: trunking.ProtocolDMRTier2}},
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
	done := make(chan error, 1)
	go func() { done <- d.runWidebandWithRetry(ctx, eng) }()

	first := drv.device(0)
	eventually(t, "the engine to stream the SDR", func() bool { return first.streamCount() > 0 })
	select {
	case <-tap:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel received no IQ before the drop")
	}

	first.drop()
	eventually(t, "the SDR to be reopened", func() bool { return drv.device(1) != nil })
	second := drv.device(1)
	eventually(t, "the engine to stream the reopened SDR", func() bool { return second.streamCount() > 0 })

	// IQ from before the drop may still sit in the tap's queue: empty it,
	// then wait for IQ the restarted engine produced.
	for drained := false; !drained; {
		select {
		case <-tap:
		default:
			drained = true
		}
	}
	select {
	case <-tap:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel received no IQ after the SDR was reopened: the restarted engine is stuck in its tuner bank")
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

// TestRunWidebandWithRetry_FatalWhenTheSDRNeverComesBack: an SDR that stays
// off the bus uses the budget up and the daemon exits, so a process
// supervisor can start a clean one. It used to keep running without voice.
func TestRunWidebandWithRetry_FatalWhenTheSDRNeverComesBack(t *testing.T) {
	shortRetryBackoffs(t, 2*time.Millisecond, 2*time.Millisecond, 2*time.Millisecond)
	const serial = "DROP-WB-GONE"

	drv := &dropSDRDriver{name: "fake-drop-wideband-gone", serial: serial}
	sdr.Register(drv)
	log := slog.New(slog.DiscardHandler)
	pool := sdr.NewPool(log)
	if err := pool.Open(2_400_000, []sdr.Hint{{Serial: serial, Role: sdr.RoleWideband}}); err != nil {
		t.Fatalf("pool.Open: %v", err)
	}
	defer pool.Close()
	entry := pool.FindBySerial(serial)
	br := iqtap.New(entry.Device, 0, log)
	bus := events.NewBus(8)
	defer bus.Close()
	eng, err := widebandt2.New(widebandt2.Options{
		Log: log, Bus: bus, Device: br, Serial: serial,
		SampleRateHz: 2_400_000, CenterFreqHz: 856_750_000,
		Channels: []widebandt2.ChannelConfig{{FrequencyHz: 856_437_500, SystemName: "wbsys"}},
		Systems:  []trunking.System{{Name: "wbsys", Protocol: trunking.ProtocolDMRTier2}},
	})
	if err != nil {
		t.Fatalf("widebandt2.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &Daemon{log: log, bus: bus, pool: pool, iqBrokers: map[string]*iqtap.Broker{serial: br}, cancel: cancel}
	done := make(chan error, 1)
	go func() { done <- d.runWidebandWithRetry(ctx, eng) }()

	first := drv.device(0)
	eventually(t, "the engine to stream the SDR", func() bool { return first.streamCount() > 0 })
	drv.absent.Store(1 << 20) // gone for good
	first.drop()

	select {
	case got := <-done:
		if !errors.Is(got, widebandt2.ErrIQStreamClosed) {
			t.Errorf("loop returned %v, want the stream death that started the recovery", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop kept running with the SDR gone and the budget spent")
	}
	fatal := d.takeFatal()
	if fatal == nil {
		t.Fatal("no fatal recorded: the daemon would run on without its voice path")
	}
	if !strings.Contains(fatal.Error(), "not present after") {
		t.Errorf("fatal = %q, want it to say the SDR did not come back", fatal)
	}
}

// controlDropRig is a control SDR, a real hunt supervisor and a real control
// decoder on a Motorola system, plus a stand-in for the one thing the test
// cannot produce: a control channel on the air. While answering is set, each
// hunt round is answered with the lock a decoding pipeline would publish.
type controlDropRig struct {
	drv       *dropSDRDriver
	d         *Daemon
	sup       *cchunt.Supervisor
	answering atomic.Bool
	done      chan error

	// cache is the supervisor's lock cache: the hunter writes it when its
	// own wait saw the lock. owed is the hunt round still waiting for one.
	cache *trunking.Cache
	mu    sync.Mutex
	owed  *trunking.HuntProgress
}

// answer publishes the lock a decoding pipeline would, for the hunt round
// still owed one, until that round has taken it. The hunter discards what is
// queued for it once it has tuned, and a stand-in that answers in the same
// instant can land in that discard (a real pipeline locks tens of
// milliseconds later): the supervisor then reads locked while the round
// waits out its dwell and fails, and the test is no longer about a parked
// lock. PR #1493's first CI run failed that way in the cchunt package.
func (r *controlDropRig) answer(bus *events.Bus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.owed == nil {
		return
	}
	e, ok := r.cache.Get(r.owed.System)
	taken := ok && e.LastFrequencyHz == r.owed.AttemptedFreqHz && !e.LastLockAt.Before(r.owed.At)
	if !r.answering.Load() || taken {
		r.owed = nil
		return
	}
	bus.Publish(events.Event{
		Kind:    events.KindCCLocked,
		Payload: motorola.LockState{FrequencyHz: r.owed.AttemptedFreqHz, SystemID: 0x2A1B},
	})
}

const controlDropCC = 859_237_500

func newControlDropRig(t *testing.T, ctx context.Context, cancel context.CancelFunc, serial string) *controlDropRig {
	t.Helper()
	rig := &controlDropRig{drv: &dropSDRDriver{name: "fake-drop-" + serial, serial: serial}, done: make(chan error, 1)}
	sdr.Register(rig.drv)
	log := slog.New(slog.DiscardHandler)
	pool := sdr.NewPool(log)
	if err := pool.Open(2_048_000, []sdr.Hint{{Serial: serial, Role: sdr.RoleControl}}); err != nil {
		t.Fatalf("pool.Open: %v", err)
	}
	t.Cleanup(func() { pool.Close() })
	entry := pool.FindBySerial(serial)
	if entry == nil {
		t.Fatal("the control SDR is not in the pool")
	}
	bus := events.NewBus(256)
	t.Cleanup(bus.Close)
	sys := trunking.System{
		Name:             "MSP",
		Protocol:         trunking.ProtocolMotorola,
		ControlChannels:  []uint32{controlDropCC},
		MotorolaBandPlan: "800_standard",
	}
	cache, err := trunking.OpenCache(filepath.Join(t.TempDir(), "cc-cache.json"))
	if err != nil {
		t.Fatalf("OpenCache: %v", err)
	}
	rig.cache = cache
	sup, err := cchunt.New(cchunt.Options{
		Bus:            bus,
		Log:            log,
		Tuner:          entry.Device,
		Cache:          cache,
		Systems:        []trunking.System{sys},
		Dwell:          150 * time.Millisecond,
		InitialBackoff: 20 * time.Millisecond,
		MaxBackoff:     40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("cchunt.New: %v", err)
	}
	rig.sup = sup
	opts := ccdecoder.Options{
		Bus:          bus,
		IQ:           entry.Device,
		Tuner:        entry.Device,
		Systems:      []trunking.System{sys},
		SampleRateHz: 2_048_000,
		Log:          log,
	}
	dec, err := ccdecoder.New(opts)
	if err != nil {
		t.Fatalf("ccdecoder.New: %v", err)
	}
	rig.d = &Daemon{
		log:               log,
		bus:               bus,
		systems:           []trunking.System{sys},
		pool:              pool,
		controlSerial:     serial,
		controlSampleRate: 2_048_000,
		ccDecoder:         dec,
		ccDecoderOpts:     opts,
		cchuntSup:         sup,
		cancel:            cancel,
	}

	// The control channel on the air.
	rig.answering.Store(true)
	sub := bus.Subscribe()
	go func() {
		defer sub.Close()
		again := time.NewTicker(5 * time.Millisecond)
		defer again.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-again.C:
				rig.answer(bus)
			case ev, ok := <-sub.C:
				if !ok {
					return
				}
				p, isProgress := ev.Payload.(trunking.HuntProgress)
				if ev.Kind != events.KindHuntProgress || !isProgress {
					continue
				}
				rig.mu.Lock()
				rig.owed = nil
				if rig.answering.Load() {
					rig.owed = &p
				}
				rig.mu.Unlock()
				rig.answer(bus)
			}
		}
	}()

	go func() { _ = sup.Run(ctx) }()
	go func() { rig.done <- rig.d.runCCDecoderWithRetry(ctx) }()
	return rig
}

// locked reports a lock the hunt round itself took: the supervisor's state
// reads locked and no round is still owed its answer, so the supervisor is
// parked on the lock.
func (r *controlDropRig) locked() bool {
	r.mu.Lock()
	owed := r.owed != nil
	r.mu.Unlock()
	if owed {
		return false
	}
	for _, st := range r.sup.Snapshot() {
		if st.State == cchunt.StateLocked {
			return true
		}
	}
	return false
}

func (r *controlDropRig) decoder() *ccdecoder.Decoder {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	return r.d.ccDecoder
}

// TestRunCCDecoderWithRetry_HuntsAgainOnTheReopenedSDR is the second #1487
// regression. The control SDR dropped while its Motorola system was locked
// and was reopened a second later:
//
//	INFO sdr: reacquired serial=20918818 role=control
//	INFO daemon: ccdecoder: control SDR reacquired
//	INFO cchunt: control tuner swapped (reacquired)
//
// and then nothing for 17 hours: no "cc locked", no grant, no call, and
// nothing above INFO. The hunt was parked on a lock that only a cc.lost from
// the decoder's pipeline could end, and the rebuilt decoder had no pipeline
// until a hunt gave it one. The reopened SDR was never tuned.
//
// After a reopen the new handle must be tuned to the control channel, the
// rebuilt decoder must get its pipeline, and the lock must come back.
func TestRunCCDecoderWithRetry_HuntsAgainOnTheReopenedSDR(t *testing.T) {
	shortRetryBackoffs(t, 5*time.Millisecond, 10*time.Millisecond, 25*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig := newControlDropRig(t, ctx, cancel, "DROP-CC")

	first := rig.drv.device(0)
	eventually(t, "the first lock", rig.locked)
	if !first.tunedTo(controlDropCC) {
		t.Fatal("the first hunt did not tune the SDR to the control channel")
	}
	firstDecoder := rig.decoder()

	first.drop()

	eventually(t, "the SDR to be reopened", func() bool { return rig.drv.device(1) != nil })
	second := rig.drv.device(1)
	eventually(t, "the reopened SDR to be tuned to the control channel", func() bool {
		return second.tunedTo(controlDropCC)
	})
	eventually(t, "the rebuilt decoder to have a pipeline for the system", func() bool {
		dec := rig.decoder()
		if dec == firstDecoder {
			return false
		}
		h, ok := dec.IQHealth("MSP")
		return ok && h.PipelineActive
	})
	eventually(t, "the lock to come back", rig.locked)

	select {
	case err := <-rig.done:
		t.Fatalf("the control decoder loop ended: %v", err)
	default:
	}
	if fatal := rig.d.takeFatal(); fatal != nil {
		t.Errorf("recordFatal fired during a recovery that worked: %v", fatal)
	}
}

func shortRelockDeadline(t *testing.T, deadline time.Duration) {
	t.Helper()
	oldDeadline, oldPoll := ccRelockDeadline, ccRelockPoll
	ccRelockDeadline, ccRelockPoll = deadline, 10*time.Millisecond
	t.Cleanup(func() { ccRelockDeadline, ccRelockPoll = oldDeadline, oldPoll })
}

// TestControlRelockDeadline_FatalWhenNothingLocksAfterAReopen: the reopened
// SDR streams, the hunt runs, and no control channel locks. That state used
// to be silent and permanent; it now ends the daemon after ccRelockDeadline
// so a process supervisor starts a clean one.
func TestControlRelockDeadline_FatalWhenNothingLocksAfterAReopen(t *testing.T) {
	shortRetryBackoffs(t, 5*time.Millisecond, 10*time.Millisecond, 25*time.Millisecond)
	shortRelockDeadline(t, 400*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig := newControlDropRig(t, ctx, cancel, "DROP-CC-DEAF")

	eventually(t, "the first lock", rig.locked)
	rig.answering.Store(false) // nothing decodes after the reopen
	rig.drv.device(0).drop()

	eventually(t, "the fatal", func() bool { return rig.d.takeFatal() != nil })
	fatal := rig.d.takeFatal().Error()
	for _, want := range []string{"no control channel locked", "DROP-CC-DEAF", "MSP"} {
		if !strings.Contains(fatal, want) {
			t.Errorf("fatal = %q, want it to mention %q", fatal, want)
		}
	}
}

// TestControlRelockDeadline_QuietWhenTheLockComesBack: the deadline passing
// after a recovery that worked changes nothing.
func TestControlRelockDeadline_QuietWhenTheLockComesBack(t *testing.T) {
	shortRetryBackoffs(t, 5*time.Millisecond, 10*time.Millisecond, 25*time.Millisecond)
	shortRelockDeadline(t, 300*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig := newControlDropRig(t, ctx, cancel, "DROP-CC-BACK")

	eventually(t, "the first lock", rig.locked)
	rig.drv.device(0).drop()
	eventually(t, "the SDR to be reopened", func() bool { return rig.drv.device(1) != nil })
	eventually(t, "the lock to come back", rig.locked)

	time.Sleep(500 * time.Millisecond) // past the deadline
	if fatal := rig.d.takeFatal(); fatal != nil {
		t.Errorf("recordFatal fired although the lock came back: %v", fatal)
	}
}

// TestControlRelockSettled pins what excuses the deadline.
func TestControlRelockSettled(t *testing.T) {
	was := []string{"A"}
	cases := []struct {
		name string
		snap []cchunt.SystemStatus
		want bool
	}{
		{"still hunting", []cchunt.SystemStatus{{Name: "A", State: cchunt.StateHunting}}, false},
		{"failed round", []cchunt.SystemStatus{{Name: "A", State: cchunt.StateFailed}}, false},
		{"locked again", []cchunt.SystemStatus{{Name: "A", State: cchunt.StateLocked}}, true},
		{"the other system locked", []cchunt.SystemStatus{{Name: "A", State: cchunt.StateFailed}, {Name: "B", State: cchunt.StateLocked}}, true},
		{"held by the operator", []cchunt.SystemStatus{{Name: "A", State: cchunt.StateHeld}}, true},
		{"another system held", []cchunt.SystemStatus{{Name: "A", State: cchunt.StateHunting}, {Name: "B", State: cchunt.StateHeld}}, false},
	}
	for _, tc := range cases {
		if got := controlRelockSettled(tc.snap, was); got != tc.want {
			t.Errorf("%s: settled = %v, want %v", tc.name, got, tc.want)
		}
	}
}
