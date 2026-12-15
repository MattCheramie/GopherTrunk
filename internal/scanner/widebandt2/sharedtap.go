package widebandt2

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// Shared taps: narrowband streams opened on the engine's own overlap-save
// bank by consumers outside the engine (wideband voice taps, P25 Phase 2
// signalling taps). With the overlap-save bank the forward FFT of each block
// is already paid for the engine's channels, so another tap costs one small
// inverse FFT per block, where a wbvoice.VirtualTuner on its own runs a whole
// DDC over the raw wideband stream for every call.

// ErrNoSharedTaps is returned by OpenSharedTap / SharedTapRateHz when the
// engine's bank is not the overlap-save bank (tuner_strategy other than ols,
// or ols that fell back to DDC).
var ErrNoSharedTaps = errors.New("widebandt2: shared taps need the overlap-save tuner strategy")

// SharedTap is one narrowband stream on the engine's bank. Its sink runs on
// the engine's pump goroutine and never blocks it: each block is copied and
// sent without waiting, and a block the consumer has no room for is dropped
// and counted.
type SharedTap struct {
	bank    *tuner.OverlapSaveBank
	id      tuner.TapID
	rateHz  float64
	c       chan []complex64
	dropped atomic.Uint64
	once    sync.Once
	onClose func()
	// missed reads the engine's count of chunks drained unprocessed while
	// suspended; missedBase is its value when the tap opened.
	missed     func() uint64
	missedBase uint64
}

// C delivers the tap's narrowband IQ in whole blocks (20 ms each, several
// when one input chunk completed several). It is closed by Close.
func (t *SharedTap) C() <-chan []complex64 { return t.c }

// Dropped is the number of deliveries lost because C was full.
func (t *SharedTap) Dropped() uint64 { return t.dropped.Load() }

// Missed is the number of input chunks the engine drained without
// channelizing while the tap was open. The engine does that while a hunt
// borrows its SDR (Suspend), and the tap delivers nothing for that stretch,
// so a call recorded across it is missing that IQ: the voice tap counts it as
// loss, as it counts the driver's dropped chunks.
func (t *SharedTap) Missed() uint64 {
	if t.missed == nil {
		return 0
	}
	return t.missed() - t.missedBase
}

// RateHz is the tap's exact output rate.
func (t *SharedTap) RateHz() float64 { return t.rateHz }

// Close removes the tap from the bank and closes C. Safe from any goroutine,
// with or without the engine running; idempotent.
func (t *SharedTap) Close() {
	t.once.Do(func() {
		_ = t.bank.RemoveTap(t.id) // after it returns the sink cannot run again
		close(t.c)
		if t.onClose != nil {
			t.onClose()
		}
	})
}

func (t *SharedTap) sink(out []complex64) {
	if len(out) == 0 {
		return
	}
	cp := make([]complex64, len(out))
	copy(cp, out)
	select {
	case t.c <- cp:
	default:
		t.dropped.Add(1)
	}
}

// sharedTapDepth sizes a shared tap's channel in TIME, like the iqtap
// broker's subscribers (iqtap.SubBufferLatency): one entry per bank block
// for that long. A delivery is at least one block, so the channel holds at
// least that much IQ whatever the input chunk size.
func sharedTapDepth(blocksPerSecond float64) int {
	d := int(math.Ceil(iqtap.SubBufferLatency.Seconds() * blocksPerSecond))
	if d < 4 {
		d = 4
	}
	return d
}

// SharedTapsAvailable reports whether OpenSharedTap can work: the engine
// runs the overlap-save bank.
func (e *Engine) SharedTapsAvailable() bool {
	_, ok := e.bank.(*tuner.OverlapSaveBank)
	return ok
}

// SharedTapRateHz returns the exact rate a shared tap asking for outRateHz
// emits (outRateHz ≤ 0 selects 48 kHz), or why it cannot be opened.
func (e *Engine) SharedTapRateHz(outRateHz float64) (float64, error) {
	ols, ok := e.bank.(*tuner.OverlapSaveBank)
	if !ok {
		return 0, ErrNoSharedTaps
	}
	if outRateHz <= 0 {
		outRateHz = narrowbandRateHz
	}
	if !ols.SupportsRate(outRateHz) {
		return 0, fmt.Errorf("widebandt2: shared tap rate %.0f Hz does not fit the overlap-save block geometry", outRateHz)
	}
	return ols.ActualRateFor(outRateHz), nil
}

// PrepareSharedTaps designs the mask a shared tap at outRateHz (≤ 0: 48 kHz)
// uses, so that the first call to open one does not: an engine whose own
// channels run at another rate, or that has none (a voice-only engine, a
// group member, a TETRA-only engine), would otherwise design it inside that
// call's StreamIQ, tens of milliseconds at 2.4 MS/s and over a hundred at
// 10 MS/s before the call's first sample. The daemon calls it once, when it
// binds the SDR's voice taps to the engine.
func (e *Engine) PrepareSharedTaps(outRateHz float64) error {
	ols, ok := e.bank.(*tuner.OverlapSaveBank)
	if !ok {
		return ErrNoSharedTaps
	}
	if outRateHz <= 0 {
		outRateHz = narrowbandRateHz
	}
	return ols.PrepareTapRate(outRateHz)
}

// OpenSharedTap opens a tap at offsetHz from the dongle's centre on the
// engine's overlap-save bank, emitting outRateHz (≤ 0: 48 kHz) through the
// wide mask (the DDC-matching response a VirtualTuner's own DDC has). It
// may be called from any goroutine, before or while the engine runs; the tap
// starts at the bank's next block. The caller must Close it.
func (e *Engine) OpenSharedTap(offsetHz, outRateHz float64) (*SharedTap, error) {
	ols, ok := e.bank.(*tuner.OverlapSaveBank)
	if !ok {
		return nil, ErrNoSharedTaps
	}
	if outRateHz <= 0 {
		outRateHz = narrowbandRateHz
	}
	t := &SharedTap{
		bank:       ols,
		c:          make(chan []complex64, sharedTapDepth(ols.BlocksPerSecond())),
		missed:     e.suspendedChunks.Load,
		missedBase: e.suspendedChunks.Load(),
	}
	id, rate, err := ols.OpenTap(offsetHz, outRateHz, 0, t.sink)
	if err != nil {
		return nil, fmt.Errorf("widebandt2: shared tap offset=%.0f Hz rate=%.0f Hz: %w", offsetHz, outRateHz, err)
	}
	t.id, t.rateHz = id, rate
	e.sharedTaps.Add(1)
	t.onClose = func() { e.sharedTaps.Add(-1) }
	return t, nil
}
