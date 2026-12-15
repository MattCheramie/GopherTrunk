package tuner

import (
	"fmt"
	"math"
	"sync"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/window"
)

// OverlapSaveBank is a Bank built on fast convolution (overlap-save): one
// forward FFT per block of the wideband stream is shared by every tap, and
// each tap takes the bins around its own frequency, multiplies them by its
// filter's frequency response, and runs a small inverse FFT at its own output
// rate. The inverse FFT both filters and decimates, so a tap costs a few
// microseconds per block whatever the input rate, and any rate that is a
// multiple of the bin spacing can be emitted (48 kHz DMR / P25 beside 144 kHz
// TETRA).
//
// The channelizer is Mark Borgerding's ("Turning Overlap-Save into a
// Multiband Mixing, Downsampling Filter Bank", IEEE Signal Processing
// Magazine, March 2006). The per-block phase correction for a shift that is
// not a multiple of the overlap factor is equation (12) of Renfors,
// Yli-Kaakinen and harris, "Analysis and Design of Efficient and Flexible
// Fast-Convolution Based Multirate Filter Banks", IEEE Transactions on Signal
// Processing, August 2014. Phil Karn, KA9Q, brought the design to this kind
// of SDR.
//
// Block geometry (olsBlocksPerSecond, olsOverlapDiv): each block advances
// hop = inRate/50 samples (20 ms) and transforms hop + hop/4 samples, so the
// bins are 40 Hz apart at every rate and a tap at rate r runs an r/40-point
// inverse FFT and keeps its last r/50 outputs. The filter's impulse response
// may be at most hop/4 + 1 input samples (the overlap), which fixes the
// sharpest transition band at about 1.3 kHz for a 100 dB stopband,
// independent of the input rate.
//
// A tap's frequency is reached in two steps: a whole-bin shift (k bins, done
// for free by which bins it takes) and a fine-tune NCO at the output rate for
// the residual (at most ±20 Hz). Block b starts at absolute input sample
// b·hop, so a k-bin shift needs a per-block phase correction to stay
// phase-continuous; it is applied with the NCO.
//
// Rates: the input rate must be a multiple of 200 Hz and inRate/40 a size the
// FFT planner (NewBlockFFT) can build; with the default planner
// that means no prime factor other than 2, 3 and 5 (2.048, 2.4, 3, 6, 6.25,
// 10 MS/s all qualify). A tap rate r must satisfy the same with r/40.
type OverlapSaveBank struct {
	inRateHz  float64
	inRate    int
	blockHz   int // blocks per second (hop = inRate/blockHz)
	hop, ovl  int // input samples per block, overlap (hop/olsOverlapDiv)
	nfft      int // hop + ovl
	binHz     float64
	defOutHz  float64
	guardFrac float64

	newFFT func(n int) (BlockFFT, error) // planner captured at construction
	fwd    BlockFFT
	buf    []complex64 // nfft time samples: [0:ovl] history, then new input
	fill   int         // samples present in buf
	next   uint64      // absolute index of the next block to complete

	// Spectra of the blocks completed by the current Process call (usually
	// zero or one), and their block indices. Grown on demand.
	specs   [][]complex64
	specIdx []uint64

	// Pump side (Process / Reset): the taps Process runs and the worker
	// pool sharding them, rebuilt from order when the tap set changes.
	live                  []*olsTap
	pool                  *tapPool
	poolTaps, poolWorkers int // what pool was built for

	// mu guards the registration state below. Tap changes (add, remove,
	// retune) from any goroutine are staged here and applied by the pump at
	// the start of the next Process call, i.e. at a block boundary.
	mu      sync.Mutex
	order   []*olsTap // registered taps, AddTap order
	dirty   bool      // order, a retune or the worker count changed
	nextID  TapID
	workers int // EnableWorkers' count; ≤ 1 = serial
	masks   map[olsMaskKey][]complex64
}

// TapID names an overlap-save tap for RemoveTap / RetuneTapID. It stays valid
// for the tap's life whatever other taps come and go.
type TapID uint64

// BlockFFT is the transform the overlap-save bank runs: Forward is the DFT and
// Inverse is n times the inverse DFT (unscaled; the bank folds 1/n into its
// masks), both out of place over Size() points. The bank holds one forward
// plan and one inverse plan per tap, and taps run on a worker pool, so a
// plan is only ever used by one goroutine at a time.
type BlockFFT interface {
	Forward(dst, src []complex64)
	Inverse(dst, src []complex64)
	Size() int
}

// NewBlockFFT plans the bank's transforms. It returns an error for a size it
// cannot build, and that is what decides which rates the bank accepts
// (SupportsRate, the constructor, AddTap*). A bank captures the planner in
// effect when it is built. The default is a complex64 plan from
// internal/dsp/fft for sizes whose only prime factors are 2, 3 and 5:
// the library behind it serves any length, but other lengths take slower
// algorithms (Rader's or Bluestein's for a large prime factor), and the
// rates that matter (2.048, 2.4, 3, 6, 6.25, 10 MS/s; 24, 48, 144 kHz taps)
// all qualify.
var NewBlockFFT = func(n int) (BlockFFT, error) {
	if !smooth235(n) {
		return nil, fmt.Errorf("size %d has a prime factor other than 2, 3 and 5", n)
	}
	return fft.New32(n), nil
}

// smooth235 reports whether n ≥ 1 has no prime factor other than 2, 3 and 5.
func smooth235(n int) bool {
	if n < 1 {
		return false
	}
	for _, p := range []int{2, 3, 5} {
		for n%p == 0 {
			n /= p
		}
	}
	return n == 1
}

// olsBlocksPerSecond and olsOverlapDiv fix the block geometry: hop =
// rate/olsBlocksPerSecond, overlap = hop/olsOverlapDiv. A second geometry can
// be benchmarked with NewOverlapSaveBankGeometry.
const (
	olsBlocksPerSecond = 50
	olsOverlapDiv      = 4
	// olsStopbandDB is the Kaiser design stopband. 100 dB keeps the mask's
	// out-of-band response below the float32 noise of the transforms.
	olsStopbandDB = 100.0
)

type olsMaskKey struct {
	rate   int
	cutoff float64
}

type olsTap struct {
	id       TapID
	offsetHz float64
	rate     int
	nOut     int // inverse FFT size, rate/binHz
	hopOut   int // kept outputs per block
	ovlOut   int // discarded leading outputs per block
	cutoffHz float64

	k     int     // whole-bin shift
	resHz float64 // residual offset − k·binHz, removed by the NCO
	mask  []complex64
	inv   BlockFFT
	bins  []complex64
	tbuf  []complex64
	tab   []complex64 // e^{−j2π·res·m/rate}, m < hopOut; nil when res == 0
	// The fine-tune phase (radians) at block blk's first output is
	// ncoBase − 2π·frac(cycPerBlk·(blk − ncoRef)) (see ncoAt): a function
	// of the block index, not an accumulator, so a tap added mid-stream
	// carries the same phase as one that was there from the start. A
	// retune re-anchors ncoBase/ncoRef at its block, kick included.
	ncoBase   float64
	ncoRef    uint64
	cycPerBlk float64 // resHz·hopOut/rate
	out       []complex64
	sink      SinkFunc

	// Staged retune (guarded by the bank's mu), applied by the pump.
	pendingRetune bool
	pendingOffset float64

	// sinkMu is held while the pump runs the tap and calls its sink, so
	// RemoveTap can wait out a call in flight; removed (under sinkMu) stops
	// any later call.
	sinkMu  sync.Mutex
	removed bool
}

// NewOverlapSaveBank builds a bank for inRateHz whose AddTap taps emit
// outRateHz with the wide (DDC-matching) mask. guardFrac reserves a fraction
// of the band at each edge, as for DDCBank.
func NewOverlapSaveBank(inRateHz, outRateHz, guardFrac float64) (*OverlapSaveBank, error) {
	return NewOverlapSaveBankGeometry(inRateHz, outRateHz, guardFrac, olsBlocksPerSecond)
}

// NewOverlapSaveBankGeometry is NewOverlapSaveBank with an explicit block rate
// (50 = 20 ms blocks, 100 = 10 ms). Shorter blocks halve the latency and the
// burst size but double the bin spacing and the minimum transition width.
func NewOverlapSaveBankGeometry(inRateHz, outRateHz, guardFrac float64, blocksPerSecond int) (*OverlapSaveBank, error) {
	in := int(math.Round(inRateHz))
	if float64(in) != inRateHz || in <= 0 {
		return nil, fmt.Errorf("tuner: overlap-save input rate %.3f Hz is not a positive integer", inRateHz)
	}
	hop, ovl, n, err := olsGeometry(in, blocksPerSecond)
	if err != nil {
		return nil, fmt.Errorf("tuner: overlap-save input rate %d Hz: %w", in, err)
	}
	plan := NewBlockFFT
	fwd, err := plan(n)
	if err != nil {
		return nil, fmt.Errorf("tuner: overlap-save input rate %d Hz: block size %d: %w", in, n, err)
	}
	if fwd.Size() != n {
		return nil, fmt.Errorf("tuner: overlap-save planner returned a %d-point plan for %d points", fwd.Size(), n)
	}
	b := &OverlapSaveBank{
		inRateHz:  inRateHz,
		inRate:    in,
		blockHz:   blocksPerSecond,
		hop:       hop,
		ovl:       ovl,
		nfft:      n,
		binHz:     inRateHz / float64(n),
		defOutHz:  outRateHz,
		guardFrac: guardFrac,
		newFFT:    plan,
		fwd:       fwd,
		buf:       make([]complex64, n),
		fill:      ovl,
		masks:     make(map[olsMaskKey][]complex64),
	}
	return b, nil
}

// olsGeometry returns the hop, overlap and FFT size for a rate, or why the
// rate does not divide into blocks. Whether the FFT size can be planned is
// the planner's answer (NewBlockFFT), not checked here.
func olsGeometry(rate, blocksPerSecond int) (hop, ovl, n int, err error) {
	if blocksPerSecond <= 0 || rate%(blocksPerSecond*olsOverlapDiv) != 0 {
		return 0, 0, 0, fmt.Errorf("not a multiple of %d Hz", blocksPerSecond*olsOverlapDiv)
	}
	hop = rate / blocksPerSecond
	ovl = hop / olsOverlapDiv
	n = hop + ovl
	return hop, ovl, n, nil
}

// planTap plans a tap's inverse transform of n points with the bank's planner.
func (b *OverlapSaveBank) planTap(rate, n int) (BlockFFT, error) {
	inv, err := b.newFFT(n)
	if err != nil {
		return nil, fmt.Errorf("tuner: overlap-save tap rate %d Hz: block size %d: %w", rate, n, err)
	}
	if inv.Size() != n {
		return nil, fmt.Errorf("tuner: overlap-save planner returned a %d-point plan for %d points", inv.Size(), n)
	}
	return inv, nil
}

// TransitionHz is the mask's design transition width (the Kaiser estimate for
// olsStopbandDB with an overlap+1-tap filter): about 1282 Hz at 20 ms blocks.
func (b *OverlapSaveBank) TransitionHz() float64 {
	return (olsStopbandDB - 8) * b.inRateHz / (2.285 * 2 * math.Pi * float64(b.ovl))
}

// maxCutoffHz is the widest −6 dB cutoff a tap at rate r may have: the whole
// transition band must end inside ±r/2, because everything outside the r/40
// bins the tap takes is discarded (decimating in frequency aliases in time
// anything left there), with a further half-transition of margin.
func (b *OverlapSaveBank) maxCutoffHz(rate float64) float64 {
	return rate/2 - b.TransitionHz()
}

// WideCutoffHz is the −6 dB cutoff the default (wide) mask uses for a tap at
// rate r: chosen so the −3 dB point sits where DDCBank's does (0.4625·r,
// measured: 22.2 kHz for a 48 kHz tap, 66.4 kHz for 144 kHz), capped by
// maxCutoffHz. The OLS mask is much sharper than the DDC's resampler, so the
// wide mask passes the same in-band width while rejecting what the DDC's
// −6 dB-at-Nyquist edge lets alias in.
func (b *OverlapSaveBank) WideCutoffHz(rate float64) float64 {
	c := 0.4625*rate + 0.12*b.TransitionHz()
	return math.Min(c, b.maxCutoffHz(rate))
}

// AddTap registers a tap at the bank's default output rate with the wide mask.
func (b *OverlapSaveBank) AddTap(offsetHz float64, sink SinkFunc) error {
	_, err := b.AddTapAtRate(offsetHz, b.defOutHz, sink)
	return err
}

// AddTapAtRate registers a tap at its own output rate with the wide mask and
// returns that rate, which is exact.
func (b *OverlapSaveBank) AddTapAtRate(offsetHz, outRateHz float64, sink SinkFunc) (float64, error) {
	_, r, err := b.OpenTap(offsetHz, outRateHz, 0, sink)
	return r, err
}

// AddTapFiltered registers a tap whose mask is the channel filter: −6 dB at
// ±halfBandwidthHz (e.g. 6250 for a 12.5 kHz channel). halfBandwidthHz must
// not exceed outRateHz/2 − TransitionHz.
func (b *OverlapSaveBank) AddTapFiltered(offsetHz, outRateHz, halfBandwidthHz float64, sink SinkFunc) (float64, error) {
	if halfBandwidthHz <= 0 {
		return 0, fmt.Errorf("tuner: overlap-save half bandwidth %.0f Hz must be positive", halfBandwidthHz)
	}
	_, r, err := b.OpenTap(offsetHz, outRateHz, halfBandwidthHz, sink)
	return r, err
}

// OpenTap registers a tap and returns its handle and exact output rate.
// halfBandwidthHz 0 selects the wide mask (AddTapAtRate), > 0 the channel
// filter (AddTapFiltered); outRateHz ≤ 0 the bank's default rate.
//
// It is safe to call from any goroutine, including while Process runs on
// another: the tap joins at the start of the next Process call and its first
// output is the first block that call completes. Its output from then on is
// exactly (bit for bit) what a tap registered before the first Process call
// emits for the same blocks, and no other tap's output changes.
func (b *OverlapSaveBank) OpenTap(offsetHz, outRateHz, halfBandwidthHz float64, sink SinkFunc) (TapID, float64, error) {
	if outRateHz <= 0 {
		outRateHz = b.defOutHz
	}
	cutoff := b.WideCutoffHz(outRateHz)
	if halfBandwidthHz != 0 {
		if max := b.maxCutoffHz(outRateHz); halfBandwidthHz < 0 || halfBandwidthHz > max {
			return 0, 0, fmt.Errorf("tuner: overlap-save half bandwidth %.0f Hz outside (0, %.0f] for a %.0f Hz tap", halfBandwidthHz, max, outRateHz)
		}
		cutoff = halfBandwidthHz
	}
	if sink == nil {
		return 0, 0, fmt.Errorf("tuner: overlap-save tap needs a sink")
	}
	if !b.offsetInBand(offsetHz) {
		return 0, 0, ErrOffsetOutOfBand
	}
	r := int(math.Round(outRateHz))
	if float64(r) != outRateHz || r > b.inRate {
		return 0, 0, fmt.Errorf("tuner: overlap-save tap rate %.3f Hz must be an integer ≤ the input rate", outRateHz)
	}
	hopOut, ovlOut, nOut, err := olsGeometry(r, b.blockHz)
	if err != nil {
		return 0, 0, fmt.Errorf("tuner: overlap-save tap rate %d Hz: %w", r, err)
	}
	inv, err := b.planTap(r, nOut)
	if err != nil {
		return 0, 0, err
	}
	t := &olsTap{
		rate: r, nOut: nOut, hopOut: hopOut, ovlOut: ovlOut, cutoffHz: cutoff,
		mask: b.mask(r, nOut, cutoff),
		inv:  inv,
		bins: make([]complex64, nOut),
		tbuf: make([]complex64, nOut),
		sink: sink,
	}
	b.tune(t, offsetHz) // ncoBase = ncoRef = 0: the from-the-start phase
	b.mu.Lock()
	b.nextID++
	t.id = b.nextID
	b.order = append(b.order, t)
	b.dirty = true
	b.mu.Unlock()
	return t.id, float64(r), nil
}

// RemoveTap unregisters a tap. Safe from any goroutine while Process runs,
// except from the removed tap's own sink (it waits for that sink to return).
// When it returns the sink is not running and will not be called again; the
// other taps' output is unaffected.
func (b *OverlapSaveBank) RemoveTap(id TapID) error {
	b.mu.Lock()
	var t *olsTap
	for i, x := range b.order {
		if x.id == id {
			t = x
			b.order = append(b.order[:i:i], b.order[i+1:]...)
			break
		}
	}
	if t != nil {
		b.dirty = true
	}
	b.mu.Unlock()
	if t == nil {
		return fmt.Errorf("tuner: RemoveTap: no tap %d", id)
	}
	t.sinkMu.Lock()
	t.removed = true
	t.sinkMu.Unlock()
	return nil
}

// tune sets a tap's bin shift, residual and NCO table for offsetHz. On a
// registered tap only the pump calls it (applyRetune).
func (b *OverlapSaveBank) tune(t *olsTap, offsetHz float64) {
	t.offsetHz = offsetHz
	t.k = int(math.Round(offsetHz / b.binHz))
	t.resHz = offsetHz - float64(t.k)*b.binHz
	t.cycPerBlk = t.resHz * float64(t.hopOut) / float64(t.rate)
	t.tab = nil
	if t.resHz != 0 {
		t.tab = make([]complex64, t.hopOut)
		for m := range t.tab {
			s, c := math.Sincos(-2 * math.Pi * t.resHz * float64(m) / float64(t.rate))
			t.tab[m] = complex(float32(c), float32(s))
		}
	}
}

// mask returns (and caches) the frequency response a tap of rate r and cutoff
// applies to its nOut bins, natural FFT order (bin 0 = the tap's centre,
// positive offsets upward, negative from the top), with the forward FFT's n
// gain removed.
//
// The filter is a causal linear-phase Kaiser-windowed sinc of ovl+1 input
// taps, centred at ovl/2: an overlap-save block's first ovl outputs are the
// ones a filter of that length wraps into, which is exactly the part each
// tap discards (its first nOut/5 outputs = ovl input samples). Its group delay
// is ovl/2 input samples (10 ms·0.25/2 = 2.5 ms at 20 ms blocks). It is
// designed at the input rate, transformed at nfft points, and the nOut bins
// around DC are kept; maxCutoffHz keeps everything dropped in the stopband.
func (b *OverlapSaveBank) mask(r, nOut int, cutoff float64) []complex64 {
	key := olsMaskKey{r, cutoff}
	b.mu.Lock()
	m, ok := b.masks[key]
	b.mu.Unlock()
	if ok {
		return m
	}
	taps := b.ovl + 1
	beta := 0.1102 * (olsStopbandDB - 8.7)
	w := window.Kaiser(taps, beta)
	fc := cutoff / b.inRateHz
	mid := float64(taps-1) / 2
	h := make([]float64, taps)
	var sum float64
	for i := range h {
		x := float64(i) - mid
		v := 2 * fc
		if x != 0 {
			v = math.Sin(2*math.Pi*fc*x) / (math.Pi * x)
		}
		h[i] = v * w[i]
		sum += h[i]
	}
	// Response at the nOut bin frequencies f·binHz, f ∈ (−nOut/2, nOut/2]:
	// linear phase, H(f) = e^{−j2πf·mid/nfft}·A(f) with the real, even
	// A(f) = Σ h[i]·cos(2πf(i−mid)/nfft), evaluated once per |f|.
	half := (nOut + 1) / 2
	amp := make([]float64, nOut/2+1)
	for f := range amp {
		amp[f] = olsAmplitudeAt(h, mid, 2*math.Pi*float64(f)/float64(b.nfft)) / sum
	}
	scale := 1 / float64(b.nfft)
	m = make([]complex64, nOut)
	for j := range m {
		f := j
		if j >= half {
			f = j - nOut
		}
		a := amp[absInt(f)] * scale
		s, c := math.Sincos(-2 * math.Pi * float64(f) * mid / float64(b.nfft))
		m[j] = complex(float32(a*c), float32(a*s))
	}
	b.mu.Lock()
	if prev, ok := b.masks[key]; ok {
		m = prev // built concurrently; keep one copy
	} else {
		b.masks[key] = m
	}
	b.mu.Unlock()
	return m
}

// olsAmplitudeAt evaluates A(ω) = Σ h[i]·cos(ω(i−mid)) with a Chebyshev cosine
// recurrence (cos((n+1)x) = 2cos(x)cos(nx) − cos((n−1)x)), anchored at the
// first tap and re-anchored every 256 terms to bound the error growth.
func olsAmplitudeAt(h []float64, mid, om float64) float64 {
	var acc float64
	n := len(h)
	for start := 0; start < n; start += 256 {
		end := start + 256
		if end > n {
			end = n
		}
		x0 := om * (float64(start) - mid)
		c0 := math.Cos(x0)
		cm1 := math.Cos(x0 - om)
		twoC := 2 * math.Cos(om)
		c := c0
		prev := cm1
		for i := start; i < end; i++ {
			acc += h[i] * c
			c, prev = twoC*c-prev, c
		}
	}
	return acc
}

// RetuneTap moves tap index (the index-th registered tap, in AddTap order,
// counting only taps not removed) to a new offset, keeping its rate, mask and
// sink. Like RetuneTapID it takes effect at the start of the next Process call.
func (b *OverlapSaveBank) RetuneTap(index int, offsetHz float64) error {
	if !b.offsetInBand(offsetHz) {
		return ErrOffsetOutOfBand
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if index < 0 || index >= len(b.order) {
		return fmt.Errorf("tuner: RetuneTap: no tap %d (bank has %d)", index, len(b.order))
	}
	b.stageRetune(b.order[index], offsetHz)
	return nil
}

// RetuneTapID moves a tap to a new offset from the start of the next Process
// call (a block boundary), keeping its rate, mask and sink. The NCO is kicked
// so the output stays phase-continuous across the change (see retuneKick).
// Safe from any goroutine; a second retune before that Process call replaces
// the first.
func (b *OverlapSaveBank) RetuneTapID(id TapID, offsetHz float64) error {
	if !b.offsetInBand(offsetHz) {
		return ErrOffsetOutOfBand
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range b.order {
		if t.id == id {
			b.stageRetune(t, offsetHz)
			return nil
		}
	}
	return fmt.Errorf("tuner: RetuneTapID: no tap %d", id)
}

// stageRetune records a retune for the pump. Caller holds mu.
func (b *OverlapSaveBank) stageRetune(t *olsTap, offsetHz float64) {
	t.pendingRetune = true
	t.pendingOffset = offsetHz
	b.dirty = true
}

// applyRetune retunes t at block b.next. Pump only, mu held.
func (b *OverlapSaveBank) applyRetune(t *olsTap, offsetHz float64) {
	phase := t.ncoAt(b.next)
	oldK := t.k
	b.tune(t, offsetHz)
	if dk := t.k - oldK; dk != 0 {
		phase += b.retuneKick(dk, b.next)
	}
	t.ncoBase = wrapPhase(phase)
	t.ncoRef = b.next
}

// ncoAt is the fine-tune phase at block blk's first output (blk ≥ ncoRef).
func (t *olsTap) ncoAt(blk uint64) float64 {
	if t.tab == nil {
		return t.ncoBase
	}
	c := t.cycPerBlk * float64(blk-t.ncoRef)
	return t.ncoBase - 2*math.Pi*(c-math.Floor(c))
}

// retuneKick is the output phase step that keeps a tap continuous when its
// bin shift changes by dk at block blk. The shift mixes by e^{−j2πk·n/nfft}
// at absolute input time n, but the output of block blk at its first kept
// sample is the filtered signal from n − G (G = ovl/2, the mask's group
// delay), so the mixing phase that sample carries changes by
// 2π·dk·(blk·hop − G)/nfft; adding it back makes the before and after
// outputs meet. Computed exactly in integers mod 2·nfft.
func (b *OverlapSaveBank) retuneKick(dk int, blk uint64) float64 {
	n2 := int64(2 * b.nfft)
	pos := (int64(blk%uint64(n2))*int64(2*b.hop) - int64(b.ovl)) % n2
	num := ((int64(dk)%n2 + n2) % n2 * ((pos + n2) % n2)) % n2
	return 2 * math.Pi * float64(num) / float64(n2)
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func wrapPhase(p float64) float64 {
	p = math.Mod(p, 2*math.Pi)
	if p < 0 {
		p += 2 * math.Pi
	}
	return p
}

func (b *OverlapSaveBank) offsetInBand(offsetHz float64) bool {
	half := b.inRateHz * (0.5 - b.guardFrac)
	return offsetHz >= -half && offsetHz <= half
}

// OffsetInBand reports whether AddTap would accept a tap at offsetHz.
func (b *OverlapSaveBank) OffsetInBand(offsetHz float64) bool { return b.offsetInBand(offsetHz) }

// TapCount is the number of registered taps (removed ones excluded).
func (b *OverlapSaveBank) TapCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.order)
}

// BlocksPerSecond is the block rate: each tap's output arrives in blocks of
// rate/BlocksPerSecond samples.
func (b *OverlapSaveBank) BlocksPerSecond() float64 { return float64(b.blockHz) }

// InputRateHz is the wideband rate.
func (b *OverlapSaveBank) InputRateHz() float64 { return b.inRateHz }

// OutputRateHz is the default tap rate (exact).
func (b *OverlapSaveBank) OutputRateHz() float64 { return b.defOutHz }

// ActualRateFor returns the rate a tap requesting outRateHz emits: exactly
// outRateHz (outRateHz ≤ 0 selects the default). AddTapAtRate rejects a rate
// the geometry cannot emit.
func (b *OverlapSaveBank) ActualRateFor(outRateHz float64) float64 {
	if outRateHz <= 0 {
		return b.defOutHz
	}
	return outRateHz
}

// SupportsRate reports whether a tap at outRateHz fits the block geometry and
// the bank's planner can build its inverse transform.
func (b *OverlapSaveBank) SupportsRate(outRateHz float64) bool {
	r := int(math.Round(outRateHz))
	if float64(r) != outRateHz || r <= 0 || r > b.inRate {
		return false
	}
	_, _, n, err := olsGeometry(r, b.blockHz)
	if err != nil {
		return false
	}
	_, err = b.planTap(r, n)
	return err == nil
}

// PrepareTapRate designs and caches the wide mask a tap at outRateHz (≤ 0:
// the default rate) uses, so that the first OpenTap at that rate finds it
// built instead of designing it on its own goroutine. The design evaluates
// an overlap+1-tap filter at every output bin, which grows with the input
// rate: tens of milliseconds at 2.4 MS/s and over a hundred at 10 MS/s,
// which a voice call opening the first tap at its rate would otherwise
// spend before its first sample. Safe from any goroutine; idempotent. It
// returns the error OpenTap would give for the rate.
func (b *OverlapSaveBank) PrepareTapRate(outRateHz float64) error {
	if outRateHz <= 0 {
		outRateHz = b.defOutHz
	}
	r := int(math.Round(outRateHz))
	if float64(r) != outRateHz || r > b.inRate {
		return fmt.Errorf("tuner: overlap-save tap rate %.3f Hz must be an integer ≤ the input rate", outRateHz)
	}
	_, _, nOut, err := olsGeometry(r, b.blockHz)
	if err != nil {
		return fmt.Errorf("tuner: overlap-save tap rate %d Hz: %w", r, err)
	}
	b.mask(r, nOut, b.WideCutoffHz(outRateHz))
	return nil
}

// GroupDelayOutputSamples is a tap's delay through the mask, in its output
// samples (ovl/2 input samples): 120 at 48 kHz with 20 ms blocks.
func (b *OverlapSaveBank) GroupDelayOutputSamples(rate float64) float64 {
	return float64(b.ovl) / 2 * rate / b.inRateHz
}

// EnableWorkers runs the per-tap work (bin extraction, inverse FFT, NCO, sink)
// across up to workers goroutines whenever there are at least two taps. The
// forward FFT stays on the caller's goroutine. It may be called before or
// after AddTap; the pool is resized at the next Process call when taps come
// and go. Close stops the workers.
func (b *OverlapSaveBank) EnableWorkers(workers int) {
	b.mu.Lock()
	b.workers = workers
	b.dirty = true
	b.mu.Unlock()
}

// Close stops the worker pool, if any. Idempotent. A later Process (an
// engine restarted on the same bank) builds a fresh pool if workers are
// enabled. Pump goroutine only, like Process.
func (b *OverlapSaveBank) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pool != nil {
		b.pool.close()
		b.pool = nil
	}
	b.dirty = true
}

// Reset returns the bank to its just-built state (taps keep their current
// offsets, staged changes are applied first): empty history, block counter
// and NCO phases at zero. Pump goroutine only, like Process.
func (b *OverlapSaveBank) Reset() {
	b.sync()
	clear(b.buf)
	b.fill = b.ovl
	b.next = 0
	for _, t := range b.live {
		t.ncoBase, t.ncoRef = 0, 0
	}
}

// sync applies staged tap changes at a block boundary: the live tap list,
// retunes, and the worker pool's size. Pump only.
func (b *OverlapSaveBank) sync() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.dirty {
		return
	}
	b.dirty = false
	b.live = append(b.live[:0], b.order...)
	for _, t := range b.live {
		if t.pendingRetune {
			t.pendingRetune = false
			b.applyRetune(t, t.pendingOffset)
		}
	}
	want := 0
	if b.workers > 1 && len(b.live) >= 2 {
		want = len(b.live)
	}
	if b.pool != nil && (want != b.poolTaps || b.workers != b.poolWorkers) {
		b.pool.close()
		b.pool = nil
	}
	if want > 0 && b.pool == nil {
		b.pool = newTapPool(want, b.workers)
		b.poolTaps, b.poolWorkers = want, b.workers
	}
}

// Process consumes any number of input samples. Every completed block's
// output is handed to each tap's sink, once per Process call (an empty slice
// when no block completed), as DDCBank does. Tap changes staged since the
// last call (OpenTap, RemoveTap, RetuneTap*) take effect first.
func (b *OverlapSaveBank) Process(src []complex64) {
	b.sync()
	nb := 0
	for len(src) > 0 {
		c := copy(b.buf[b.fill:], src)
		b.fill += c
		src = src[c:]
		if b.fill < b.nfft {
			break
		}
		if nb == len(b.specs) {
			b.specs = append(b.specs, make([]complex64, b.nfft))
			b.specIdx = append(b.specIdx, 0)
		}
		b.fwd.Forward(b.specs[nb], b.buf)
		b.specIdx[nb] = b.next
		b.next++
		nb++
		copy(b.buf, b.buf[b.hop:])
		b.fill = b.ovl
	}
	if b.pool != nil {
		b.pool.run(func(i int) { b.processTap(b.live[i], nb) })
		return
	}
	for _, t := range b.live {
		b.processTap(t, nb)
	}
}

// processTap runs one tap over the nb spectra of this call and calls its sink,
// unless RemoveTap got there first.
func (b *OverlapSaveBank) processTap(t *olsTap, nb int) {
	t.sinkMu.Lock()
	defer t.sinkMu.Unlock()
	if t.removed {
		return
	}
	t.out = t.out[:0]
	for s := 0; s < nb; s++ {
		b.tapBlock(t, b.specs[s], b.specIdx[s])
	}
	t.sink(t.out)
}

// tapBlock extracts, filters, inverse-transforms and tunes one block.
func (b *OverlapSaveBank) tapBlock(t *olsTap, spec []complex64, blk uint64) {
	n := b.nfft
	nOut := t.nOut
	half := (nOut + 1) / 2
	// Bins j < half are the tap's positive frequencies, k + j; the rest are
	// negative, k + j − nOut. Both wrap modulo n.
	start := ((t.k % n) + n) % n
	bins, mask := t.bins[:nOut], t.mask[:nOut]
	extract := func(j0, j1, src int) {
		for j := j0; j < j1; {
			// Copy the run that does not wrap.
			run := j1 - j
			if lim := n - src; run > lim {
				run = lim
			}
			sp := spec[src : src+run]
			bb := bins[j : j+run]
			mm := mask[j : j+run]
			for q := range sp {
				xr, xi := real(sp[q]), imag(sp[q])
				mr, mi := real(mm[q]), imag(mm[q])
				bb[q] = complex(xr*mr-xi*mi, xr*mi+xi*mr)
			}
			j += run
			src = (src + run) % n
		}
	}
	extract(0, half, start)
	extract(half, nOut, ((start+half-nOut)%n+n)%n)
	t.inv.Inverse(t.tbuf, bins)

	// Start phase: the whole-bin shift's block correction (the mix
	// e^{−j2πk·n/nfft} referenced to absolute input time n; the block's
	// first transformed sample is n = blk·hop − ovl) plus the NCO's.
	nn := int64(n)
	pos := (int64(blk%uint64(nn))*int64(b.hop) - int64(b.ovl)) % nn
	num := (int64(start) * ((pos + nn) % nn)) % nn
	ph := -2*math.Pi*float64(num)/float64(n) + t.ncoAt(blk)
	ps, pc := math.Sincos(ph)
	cr, ci := float32(pc), float32(ps)
	kept := t.tbuf[t.ovlOut:nOut]
	o := len(t.out)
	t.out = append(t.out, kept...)
	dst := t.out[o:]
	if t.tab == nil {
		for i, y := range dst {
			yr, yi := real(y), imag(y)
			dst[i] = complex(yr*cr-yi*ci, yr*ci+yi*cr)
		}
	} else {
		tab := t.tab[:len(dst)]
		for i, y := range dst {
			wr, wi := real(tab[i]), imag(tab[i])
			pr, pi := cr*wr-ci*wi, cr*wi+ci*wr
			yr, yi := real(y), imag(y)
			dst[i] = complex(yr*pr-yi*pi, yr*pi+yi*pr)
		}
	}
}
