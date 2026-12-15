package tuner

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/channelizer"
)

// ChannelizerBank is a Bank that amortises the wide-band anti-alias
// filter across all taps. A single M-channel polyphase channelizer
// splits the input into evenly-spaced bins of width InputRateHz/M; the
// tap whose requested offset is closest to a bin centre takes that
// bin's output and runs a small fine-tune DDC (NCO mixer + rational
// resampler) to remove the residual offset and decimate to OutputRateHz.
//
// CPU cost is roughly O(N_samples · log M) for the shared channelizer
// plus a small per-tap fine-tune; this wins over DDCBank once tap
// count is large (≥ 7-8 in practice).
//
// More than one tap may share a channelizer bin: each tap reads the same
// bin output and runs its own fine-tune DDC (NCO mixer keyed off its own
// residual offset + resampler), so the taps are independent downstream and
// their narrow per-protocol receivers reject the in-band neighbours.
//
// The channelizer is 2x oversampled (channelizer.Oversampled): each bin is
// emitted at 2·InputRateHz/M with the whole ±binRate/2 span inside the
// prototype's flat passband, so a tap sitting on a bin edge decodes exactly
// like one at a bin centre. The critically-sampled predecessor rolled off to
// −6 dB at the edge and folded the part of a channel that crossed it — a DMR
// repeater 0.48 bins off-centre (10 Sep IPSC report) went deaf for minutes at
// 30 dB SNR while a DDC on the same stream decoded every transmission. The
// fine-tune resampler now decimates from 2·binRate, which doubles the per-tap
// cost; the shared channelizer still leaves a dense plan several times
// cheaper than per-tap DDCs.
type ChannelizerBank struct {
	inRateHz    float64
	outRateHz   float64
	actualOutHz float64
	guardFrac   float64

	channels     int
	binRateHz    float64 // bin SPACING, InputRateHz/M
	binOutRateHz float64 // each bin's emitted rate, 2·binRateHz (oversampled)

	ch   *channelizer.Oversampled
	bins [][]complex64 // reused channelizer output buffer

	taps []*channelizerTap

	// pool, when non-nil, runs the per-tap fine-tune loop across worker
	// goroutines. Each tap owns its NCO / resampler / scratch buffers and reads
	// the shared bins read-only, so taps within one Process call are
	// independent; the pool barriers before Process returns so the caller's
	// post-Process reads (and the next chunk) never overlap a running tap. Nil
	// ⇒ the serial loop, byte-identical to the pre-pool path. See EnableWorkers.
	pool *tapPool
	// workers is the pool size EnableWorkers asked for, so a Process after
	// Close starts the pool again; 0 ⇒ serial.
	workers int
}

type channelizerTap struct {
	offsetHz   float64
	binIdx     int
	residualHz float64
	nco        *nco
	resampler  *dsp.Resampler
	mixBuf     []complex64
	outBuf     []complex64
	sink       SinkFunc
}

// NewChannelizerBank constructs a ChannelizerBank with the requested
// number of channelizer bins (must be an even number ≥ 2 — the oversampled
// structure advances M/2 samples per output). tapsPerBranch and kaiserBeta
// govern the channelizer's prototype filter; sensible defaults are 16
// and 9.0 respectively, matching the channelizer package's own tests.
func NewChannelizerBank(inRateHz, outRateHz, guardFrac float64, channels, tapsPerBranch int, kaiserBeta float64) *ChannelizerBank {
	if channels < 2 || channels%2 != 0 {
		panic("tuner: ChannelizerBank requires an even channel count >= 2")
	}
	binRateHz := inRateHz / float64(channels)
	binOutRateHz := 2 * binRateHz
	l, m := rationalRatio(outRateHz, binOutRateHz)
	return &ChannelizerBank{
		inRateHz:     inRateHz,
		outRateHz:    outRateHz,
		actualOutHz:  binOutRateHz * float64(l) / float64(m),
		guardFrac:    guardFrac,
		channels:     channels,
		binRateHz:    binRateHz,
		binOutRateHz: binOutRateHz,
		ch:           channelizer.NewOversampled(channels, tapsPerBranch, kaiserBeta),
	}
}

// AddTap registers a new tap. Several taps may share a channelizer bin;
// each gets its own fine-tune DDC keyed off its residual offset from the
// bin centre, so they decode independently (see the type doc for the
// edge-roll-off caveat). Returns ErrOffsetOutOfBand if the offset falls
// outside the usable band.
func (b *ChannelizerBank) AddTap(offsetHz float64, sink SinkFunc) error {
	if !b.offsetInBand(offsetHz) {
		return ErrOffsetOutOfBand
	}
	binIdx := b.binForOffset(offsetHz)
	binCenter := b.binCenterHz(binIdx)
	residual := offsetHz - binCenter

	l, m := rationalRatio(b.outRateHz, b.binOutRateHz)
	tapsPerBranch := (ddcStopbandTaps*m + l - 1) / l
	if tapsPerBranch < ddcMinTapsPerBranch {
		tapsPerBranch = ddcMinTapsPerBranch
	}
	tap := &channelizerTap{
		offsetHz:   offsetHz,
		binIdx:     binIdx,
		residualHz: residual,
		nco:        newNCO(residual, b.binOutRateHz),
		resampler:  dsp.NewResampler(l, m, tapsPerBranch, ddcKaiserBeta),
		sink:       sink,
	}
	b.taps = append(b.taps, tap)
	return nil
}

// MaxResidualFrac returns the largest |residual|/binRate over all taps added
// so far — a 0..0.5 measure of how close the worst-placed tap sits to its
// bin edge. With the oversampled channelizer the whole bin is in the flat
// passband, so this is a layout diagnostic, not a decode-quality cliff.
func (b *ChannelizerBank) MaxResidualFrac() float64 {
	worst := 0.0
	for _, t := range b.taps {
		if f := math.Abs(t.residualHz) / b.binRateHz; f > worst {
			worst = f
		}
	}
	return worst
}

func (b *ChannelizerBank) offsetInBand(offsetHz float64) bool {
	half := b.inRateHz * (0.5 - b.guardFrac)
	return offsetHz >= -half && offsetHz <= half
}

// binForOffset picks the channelizer bin whose centre is closest to
// offsetHz. Bins 0..M/2-1 cover positive frequencies; bins M/2..M-1
// alias negative frequencies (-Fs/2 .. 0), matching the standard FFT
// indexing convention.
func (b *ChannelizerBank) binForOffset(offsetHz float64) int {
	k := int(math.Round(offsetHz / b.binRateHz))
	k = ((k % b.channels) + b.channels) % b.channels
	return k
}

func (b *ChannelizerBank) binCenterHz(binIdx int) float64 {
	if binIdx < b.channels/2 {
		return float64(binIdx) * b.binRateHz
	}
	return float64(binIdx-b.channels) * b.binRateHz
}

// EnableWorkers parallelizes the per-tap fine-tune loop across up to workers
// goroutines. It is a no-op (leaving the serial path) when workers <= 1 or the
// tap count is below parallelTapThreshold, where the barrier overhead would
// outweigh the work. Call once after all AddTap calls and before the first
// Process; the tap set is fixed afterwards (the Bank contract forbids dynamic
// add/remove), so the shard layout is computed once. Call Close to stop the
// workers when the bank is retired.
func (b *ChannelizerBank) EnableWorkers(workers int) {
	if workers <= 1 || len(b.taps) < parallelTapThreshold {
		return
	}
	b.workers = workers
	b.pool = newTapPool(len(b.taps), workers)
}

// Close stops the worker pool, if any. Safe to call on a bank that never
// enabled workers, and idempotent. A later Process starts the pool again: the
// wideband engine closes its bank when Run stops and runs the same bank after
// an SDR reacquire.
func (b *ChannelizerBank) Close() {
	if b.pool != nil {
		b.pool.close()
		b.pool = nil
	}
}

// processTap runs one tap's fine-tune chain over its channelizer bin: NCO mix to
// remove the residual offset, rational resample to the output rate, then sink.
// It touches only this tap's own NCO / resampler / scratch buffers and reads
// b.bins read-only, so distinct taps may run concurrently (see EnableWorkers).
func (b *ChannelizerBank) processTap(t *channelizerTap) {
	bin := b.bins[t.binIdx]
	if cap(t.mixBuf) < len(bin) {
		t.mixBuf = make([]complex64, len(bin))
	} else {
		t.mixBuf = t.mixBuf[:len(bin)]
	}
	mixInto(t.mixBuf, bin, t.nco)
	t.outBuf = t.resampler.Process(t.outBuf, t.mixBuf)
	t.sink(t.outBuf)
}

// Process drives the shared channelizer once and dispatches each tap's
// bin into its fine-tune chain. With a worker pool enabled the per-tap loop
// fans out across goroutines and barriers before returning; otherwise it runs
// serially, byte-identical to the pre-pool path.
func (b *ChannelizerBank) Process(src []complex64) {
	if len(src) == 0 {
		for _, t := range b.taps {
			t.sink(nil)
		}
		return
	}
	b.bins = b.ch.Process(b.bins, src)
	if b.pool == nil && b.workers > 0 {
		b.pool = newTapPool(len(b.taps), b.workers)
	}
	if b.pool != nil {
		b.pool.run(func(i int) { b.processTap(b.taps[i]) })
		return
	}
	for _, t := range b.taps {
		b.processTap(t)
	}
}

// InputRateHz returns the wide-band sample rate.
func (b *ChannelizerBank) InputRateHz() float64 { return b.inRateHz }

// OutputRateHz returns the per-tap narrow-band sample rate the bank actually
// emits. The fine-tune resampler decimates the bin's emitted rate
// (2·InputRateHz/channels) to the construction target, but when that exact ratio exceeds the resampler
// caps the achieved rate differs by a fraction of a percent (issue #550);
// consumers should build their symbol clocks from this value.
func (b *ChannelizerBank) OutputRateHz() float64 { return b.actualOutHz }

// Reset clears the channelizer and every tap's fine-tune state so a restart
// doesn't replay stale samples.
func (b *ChannelizerBank) Reset() {
	b.ch.Reset()
	for _, t := range b.taps {
		t.nco.reset()
		t.resampler.Reset()
	}
}
