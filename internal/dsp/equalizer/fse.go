package equalizer

import "math"

// FSE is a T/2 fractionally-spaced blind (CMA) adaptive equalizer. It
// consumes two input samples per symbol — the half-symbol-earlier midpoint
// interpolant and the on-time symbol sample produced by the timing loop — and
// emits one equalized symbol.
//
// Why fractionally spaced: a symbol-spaced equalizer can only invert the
// channel at the symbol rate, so it cannot repair a sub-symbol pulse-shape
// mismatch. The P25 CQPSK/LSM receiver matched-filters with an RRC, but a real
// P25 C4FM transmitter shapes a different (CPM) pulse, so the outer ±1800 Hz
// rails arrive under-shot and the constellation closes — the symbol-spaced CMA
// cannot open it (issue #492). A T/2 equalizer spans two phases per symbol and
// therefore synthesizes the receive matched filter implicitly, correcting the
// pulse mismatch (and any multipath ISI) and is insensitive to residual symbol
// timing phase.
//
// Like CMA it is blind: the constant-modulus cost J = E[(|y|²−R²)²] needs no
// training symbols and is rotation-invariant, so the FSE runs ahead of the
// carrier (Costas) loop. The fractional spacing enlarges the cost's null space
// (degrees of freedom that leave |y| unchanged), which lets the taps random-
// walk on a clean, ISI-free channel; a small leakage term w←(1−leak)·w shrinks
// unexcited taps toward zero so real ISI sustains the taps but noise alone does
// not. The on-time centre tap is phase-pinned to the positive real axis after
// each update (as in CMA) so the downstream carrier loop does not read tap-phase
// drift as a frequency offset.
type FSE struct {
	taps     []complex64 // 2*symbolSpan taps at T/2 spacing
	hist     []complex64 // ring of the last len(taps) input samples
	histPos  int         // next write index into hist
	stepSize float32     // CMA step μ
	target   float32     // R²
	leak     float32     // per-update leakage toward zero (0 = vanilla CMA)
	center   int         // on-time centre-tap index (phase pin / output alignment)
	diverged uint64      // times the divergence guard re-seeded the taps
}

// fseDivergedFactor is how far past the constant-modulus target R² an output
// |y|² may go before the taps are judged to have diverged: 1000× in power, 31×
// in amplitude. A converged or converging equalizer on a level-controlled
// signal stays within a few times R² (a unit-modulus symbol plus noise), and
// noise at the target level passes 1000·R² with probability e⁻¹⁰⁰⁰, so the
// guard never fires on a stream the equalizer is coping with and its output is
// bit-identical there.
const fseDivergedFactor = 1000

// NewFSE builds a T/2 fractionally-spaced CMA equalizer. symbolSpan is the
// equalizer length in symbols; the filter holds 2*symbolSpan T/2-spaced taps.
// Use an even symbolSpan so the centre tap aligns with an on-time sample (the
// emission order is [mid, on], so even tap indices are on-time samples).
// stepSize is the CMA step; target is R² (1.0 for unit-modulus π/4-DQPSK after
// AGC); leak is the leakage coefficient (0 disables it; ~1e-4..1e-3 typical).
func NewFSE(symbolSpan int, stepSize, target, leak float32) *FSE {
	if symbolSpan <= 0 {
		panic("equalizer: FSE symbolSpan must be > 0")
	}
	if target <= 0 {
		panic("equalizer: FSE target must be > 0")
	}
	n := 2 * symbolSpan
	f := &FSE{
		taps:     make([]complex64, n),
		hist:     make([]complex64, n),
		stepSize: stepSize,
		target:   target,
		leak:     leak,
		center:   n / 2,
	}
	f.taps[f.center] = complex(1, 0)
	return f
}

// Reset returns the equalizer to centre-spike initial state.
func (f *FSE) Reset() {
	for i := range f.taps {
		f.taps[i] = 0
	}
	f.taps[f.center] = complex(1, 0)
	for i := range f.hist {
		f.hist[i] = 0
	}
	f.histPos = 0
}

// Diverged reports how many times the divergence guard has re-seeded the taps
// since the equalizer was built. Reset does not clear it.
func (f *FSE) Diverged() uint64 { return f.diverged }

// reseed puts the taps back to the centre spike after the guard in Process
// judged them diverged, and returns what a centre-spike equalizer puts out for
// this symbol: the on-time input sample under the centre tap. The input
// history is kept, so the stream stays aligned (one symbol out per symbol in,
// same delay) and the equalizer re-converges from pass-through on the next
// symbols. If that input sample is itself not finite the history is cleared as
// well and the symbol is reported as zero: a non-finite sample would otherwise
// sit in the delay line poisoning the next len(taps) outputs.
//
// It is counted only when the taps had actually left the centre spike, so an
// input that is merely far too large (the level ahead of the equalizer has not
// settled) passes through symbol after symbol without running the count up.
func (f *FSE) reseed(newest int) complex64 {
	moved := false
	for k, t := range f.taps {
		want := complex64(0)
		if k == f.center {
			want = complex(1, 0)
		}
		if t != want { // true for a NaN tap as well
			moved = true
			f.taps[k] = want
		}
	}
	if moved {
		f.diverged++
	}
	idx := newest - f.center
	if idx < 0 {
		idx += len(f.hist)
	}
	y := f.hist[idx]
	if !finite32(real(y)) || !finite32(imag(y)) {
		for i := range f.hist {
			f.hist[i] = 0
		}
		return 0
	}
	return y
}

// finite32 reports whether v is neither NaN nor ±Inf.
func finite32(v float32) bool {
	return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0)
}

// Taps returns a copy of the current weight vector.
func (f *FSE) Taps() []complex64 {
	out := make([]complex64, len(f.taps))
	copy(out, f.taps)
	return out
}

func (f *FSE) push(x complex64) {
	f.hist[f.histPos] = x
	f.histPos++
	if f.histPos == len(f.hist) {
		f.histPos = 0
	}
}

// Process consumes the two T/2-spaced samples of one symbol period (mid = the
// half-symbol-earlier interpolant, on = the symbol-time sample) and returns the
// equalized symbol y plus the CMA error proxy |y|²−R². The output is computed
// once, at the symbol instant, over the full 2-sps tap line; the gradient
// updates every tap against its own aligned T/2 input sample so both new
// samples participate.
func (f *FSE) Process(mid, on complex64) (complex64, float32) {
	// Shift both T/2 samples in, oldest first: the on-time sample becomes the
	// newest, the mid sample one before it.
	f.push(mid)
	f.push(on)

	n := len(f.taps)
	newest := f.histPos - 1
	if newest < 0 {
		newest = n - 1
	}

	// FIR output y = Σ_k taps[k] · hist[newest-k].
	var yr, yi float32
	idx := newest
	for k := 0; k < n; k++ {
		hr, hi := real(f.hist[idx]), imag(f.hist[idx])
		tr, ti := real(f.taps[k]), imag(f.taps[k])
		yr += tr*hr - ti*hi
		yi += tr*hi + ti*hr
		idx--
		if idx < 0 {
			idx = n - 1
		}
	}
	y := complex(yr, yi)

	mag2 := yr*yr + yi*yi
	// Divergence guard. The CMA update is cubic in the signal amplitude
	// (μ·(|y|²−R²)·y·x*), so an input far above the level the step was tuned
	// for (a transmitter keying up before the AGC ahead of this stage has
	// caught up, a fade ending, a burst of interference) multiplies the taps by
	// orders of magnitude in one update. Within a few symbols they overflow
	// float32, Inf − Inf turns them into NaN, and a NaN tap stays NaN: every
	// later output is NaN, for good. The comparison is written so that a NaN
	// |y|² fails it too.
	if !(mag2 <= f.target*fseDivergedFactor) {
		return f.reseed(newest), 0
	}
	err := mag2 - f.target

	// Leaky CMA weight update: w_k ← (1-leak)·w_k − μ·err·y·conj(x[newest-k]).
	mu := f.stepSize
	keep := 1 - f.leak
	idx = newest
	for k := 0; k < n; k++ {
		xr, xi := real(f.hist[idx]), imag(f.hist[idx])
		// y · conj(x) = (yr*xr + yi*xi) + j(yi*xr - yr*xi)
		ur := yr*xr + yi*xi
		ui := yi*xr - yr*xi
		tr, ti := real(f.taps[k]), imag(f.taps[k])
		f.taps[k] = complex(keep*tr-mu*err*ur, keep*ti-mu*err*ui)
		idx--
		if idx < 0 {
			idx = n - 1
		}
	}

	// Pin the on-time centre tap to the positive real axis (removes the CMA
	// rotation ambiguity so the carrier loop sees only the true residual).
	if ct := f.taps[f.center]; ct != 0 {
		mag := float32(math.Hypot(float64(real(ct)), float64(imag(ct))))
		derot := complex(real(ct)/mag, -imag(ct)/mag)
		for k := range f.taps {
			f.taps[k] *= derot
		}
	}
	return y, err
}
