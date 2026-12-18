package sync

import "math"

// QPSKCostas is a non-data-aided carrier-recovery loop for the
// π/4-DQPSK / QPSK family. It de-rotates a recovered symbol stream to
// remove a residual carrier-frequency offset — the error a differential
// decoder cannot fix on its own, because the differential decode cancels
// a constant carrier *phase* but not a constant per-symbol *rotation*
// (2π·Δf/baud), which instead spins the whole differential constellation
// and lands every symbol in the wrong quadrant (issue #492).
//
// The error detector is the four-fold-symmetric differential phase: for
// an ideal symbol the differential product y[n]·conj(y[n−1]) sits at the
// constellation's nominal differential phases, so 4× its angle is a
// constant (mod 2π) regardless of the data and the constellation
// alternation. That constant is 4× the per-symbol constellation rotation:
// π for the π/4-DQPSK family (rotation π/4: TETRA, P25 LSM and P25 Phase 2
// H-DQPSK, whose steps are ±π/4, ±3π/4). lockPhase carries it; pass it via
// NewQPSKCostasForRotation, or use NewQPSKCostas for the π/4 default. The
// wrapped residual of (4·angle − lockPhase), scaled back by 4, is the
// leftover per-symbol carrier rotation — recovered without any symbol
// decision, so the loop converges before polarity is known and is immune
// to the alternation that defeats a plain 4th-power-of-symbol estimator.
// Using the wrong lockPhase makes the loop hold a constant per-symbol ramp
// of (true − assumed) rotation, which OffsetHz then reports as carrier
// (π/8 per symbol = 375 Hz at 6000 baud) and which shifts the pull-in range
// off center.
//
// Despite the name it is a first-order FREQUENCY loop, not a phase-locked
// loop: each symbol's error e adds ki·e to the frequency estimate
// (reported in Hz via OffsetHz), and the de-rotation phase advances by that
// estimate alone. The estimate's time constant is 1/ki symbols: about 414
// symbols at the ~2.5 %-of-baud bandwidth both callers use, i.e. ~69 ms for
// P25 Phase 2 (150 Hz at 6000 baud) and ~86 ms for the Phase 1 CQPSK path
// (120 Hz at 4800 baud).
//
// There is deliberately no proportional phase step. Every consumer decodes
// differentially (y[n]·conj(y[n−1])), which cancels any constant phase, and
// the optional CMA equalizer the Phase 2 receiver runs in between is
// rotation-invariant, so nothing needs the absolute carrier phase tracked.
// A phase step of kp·e at symbol n lands in exactly one differential, the
// next one, and e is made of the noise on symbols n and n−1, which that
// differential shares. So the step adds to the differential's noise
// variance (about kp to first order; measured +4.7 % at Es/N0 9 dB with
// kp ≈ 0.068, the gain the second-order design gave both callers) and does
// nothing for a constant frequency error.
// TestQPSKCostasAddsNoDifferentialNoise pins this.
//
// Its unambiguous pull-in is only ±baud/8 (±π/4 per symbol), so a coarse
// acquisition — e.g. dsp.EstimateCarrierOffsetHz on the matched-filter
// output — must bring the residual inside that range before this loop is
// engaged.
type QPSKCostas struct {
	baud      float64 // symbol rate (Hz), for the Hz <-> rad/symbol conversion
	ki        float64 // frequency-estimate gain per symbol (time constant 1/ki symbols)
	freq      float64 // integrator state: estimated offset, rad/symbol
	phase     float64 // running de-rotation phase, rad
	maxFreq   float64 // clamp on |freq| (rad/symbol) — keeps a noisy start bounded
	lockPhase float64 // detector lock constant = 4× constellation rotation
	rail      int     // consecutive symbols pinned at ±maxFreq pushing further in
	prev      complex64
	have      bool
}

// costasRailReacquire is how many consecutive symbols the integrator may sit
// pinned at its ±maxFreq clamp — with the error still driving it further into
// the rail — before the loop gives up that estimate and re-acquires from zero.
// A coarse carrier mis-seed (e.g. a multipath-biased estimate, issue #492) can
// otherwise drive the integrator into the clamp and hold it there, stuck, so
// the FSW never correlates. Genuine acquisition settles in tens of symbols,
// well under this, so a converging loop is never disturbed.
const costasRailReacquire = 256

// NewQPSKCostas builds a loop at the given symbol rate. loopBWHz and damping
// are the parameters of the second-order loop this used to be; only its
// integral gain survives, ki = 4θ²/(1 + 2ζθ + θ²) with θ = loopBWHz / baudHz,
// so existing callers keep the same frequency-estimate time constant (1/ki
// symbols). Non-positive baud panics; non-positive loopBWHz or damping fall
// back to sane defaults.
func NewQPSKCostas(baudHz, loopBWHz, damping float64) *QPSKCostas {
	// Default lock phase π = 4×(π/4): the π/4-DQPSK / LSM constellation.
	return NewQPSKCostasForRotation(baudHz, loopBWHz, damping, math.Pi/4)
}

// NewQPSKCostasForRotation is NewQPSKCostas for a constellation whose
// per-symbol rotation is `rotation` rad (π/4 for the π/4-DQPSK family).
// The detector locks to 4×rotation; the wrong value leaves the loop holding
// a constant per-symbol ramp that OffsetHz reads as carrier offset.
func NewQPSKCostasForRotation(baudHz, loopBWHz, damping, rotation float64) *QPSKCostas {
	if baudHz <= 0 {
		panic("qpskcostas: baudHz must be positive")
	}
	if loopBWHz <= 0 {
		loopBWHz = baudHz * 0.0125 // ~1.25% of baud
	}
	if damping <= 0 {
		damping = 0.707
	}
	theta := loopBWHz / baudHz
	denom := 1 + 2*damping*theta + theta*theta
	ki := 4 * theta * theta / denom
	return &QPSKCostas{
		baud:      baudHz,
		ki:        ki,
		maxFreq:   math.Pi / 4, // the detector's unambiguous half-range
		lockPhase: wrapPi(4 * rotation),
	}
}

// Update consumes one recovered symbol, de-rotates it by the loop's running
// phase (the integral of the frequency estimate), advances the loop, and
// returns the de-rotated symbol. Feed the returned symbols straight to the
// differential decoder — the per-symbol carrier rotation has been removed,
// so the differential phases land back on their nominal grid. The absolute
// phase of the returned symbols is not tracked and is arbitrary.
func (c *QPSKCostas) Update(y complex64) complex64 {
	si, co := math.Sincos(-c.phase)
	rot := complex(float32(co), float32(si))
	yd := y * rot

	if c.have {
		// Differential product of consecutive de-rotated symbols. Its
		// phase is the data phase (±π/4, ±3π/4) plus whatever per-symbol
		// carrier rotation the loop has not yet removed.
		pr, pi := real(c.prev), imag(c.prev)
		yr, yi := real(yd), imag(yd)
		pdr := yr*pr + yi*pi // Re{yd · conj(prev)}
		pdi := yi*pr - yr*pi // Im{yd · conj(prev)}
		ang := math.Atan2(float64(pdi), float64(pdr))
		// Strip the four-fold data modulation (and the constellation
		// alternation): 4·ang ≡ lockPhase for any ideal symbol, so the
		// wrapped residual of (4·ang − lockPhase)/4 is the leftover
		// per-symbol carrier rotation, unambiguous over (−π/4, π/4].
		e := wrapPi(4*ang-c.lockPhase) / 4
		// A symbol that is not finite (or so large that the products above
		// overflowed to Inf − Inf) carries no phase information, and its NaN
		// error would go into both integrators, where it stays: every later
		// symbol would be de-rotated by a NaN phase. Treat it as no error.
		if math.IsNaN(e) {
			e = 0
		}
		c.freq += c.ki * e
		if c.freq > c.maxFreq {
			c.freq = c.maxFreq
		} else if c.freq < -c.maxFreq {
			c.freq = -c.maxFreq
		}
		// Anti-windup / re-acquire: if the integrator stays pinned at the clamp
		// with the error still pushing it further in, the estimate is wrong, not
		// merely large — collapse it back toward zero so the loop re-acquires
		// instead of staying railed for the whole capture (issue #492).
		if (c.freq == c.maxFreq && e > 0) || (c.freq == -c.maxFreq && e < 0) {
			c.rail++
			if c.rail >= costasRailReacquire {
				c.freq = 0
				c.rail = 0
			}
		} else {
			c.rail = 0
		}
	}
	// Frequency only: no proportional phase step (see the type comment).
	c.phase += c.freq
	c.phase = wrapPi(c.phase)
	c.prev = yd
	c.have = true
	return yd
}

// OffsetHz returns the loop's current estimate of the residual carrier
// frequency offset in Hz (freq · baud / 2π).
func (c *QPSKCostas) OffsetHz() float64 { return c.freq * c.baud / (2 * math.Pi) }

// Reset clears the loop so a stream re-sync starts from zero phase and
// zero frequency estimate.
func (c *QPSKCostas) Reset() {
	c.freq = 0
	c.phase = 0
	c.rail = 0
	c.prev = 0
	c.have = false
}

// wrapPi wraps an angle to (−π, π].
func wrapPi(a float64) float64 {
	a = math.Mod(a, 2*math.Pi)
	if a > math.Pi {
		a -= 2 * math.Pi
	} else if a <= -math.Pi {
		a += 2 * math.Pi
	}
	return a
}
