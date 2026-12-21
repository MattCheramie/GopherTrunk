package metrics

import "math"

// maxSNREstimateDB is the finite ceiling reported for a noise-free input whose
// residual is ~0 (SNR → +Inf). Returning a large finite number instead of an
// infinity keeps the estimate JSON-marshalable and self-consistent; it mirrors
// siglab's demodSNRCapDB so a value that flows through capSNR is unchanged.
const maxSNREstimateDB = 99.0

// SNRFromEVM converts an error-vector-magnitude percentage to an SNR in dB
// under the standard assumption that the residual error vector is the noise:
//
//	SNR ≈ 1 / EVM²  ⇒  SNR(dB) = −20·log10(EVM_fraction) = −20·log10(EVM%/100).
//
// It is the quick cross-check on the residual-variance estimators below — they
// should agree to within a fraction of a dB on a clean AWGN stream. Returns
// maxSNREstimateDB (a finite ceiling) for a zero EVM (a noise-free constellation).
func SNRFromEVM(evmPct float64) float64 {
	if evmPct <= 0 {
		return maxSNREstimateDB
	}
	return -20 * math.Log10(evmPct/100)
}

// SNRResidualC4FM estimates the symbol SNR of a C4FM soft stream in dB from
// the residual of each sample about its nearest ideal rail. Signal power is
// the mean square of the rails the samples were assigned to; noise power is
// the mean square residual:
//
//	SNR(dB) = 10·log10( meanSquare(assignedRail) / meanSquare(x − assignedRail) ).
//
// outer is the outer-rail reference (see EstimateOuterRailC4FM when unknown).
// This is modulation-aware (it knows the 4-level structure), so unlike a
// blind moment estimator it stays unbiased on the non-constant-modulus C4FM
// eye. Returns maxSNREstimateDB when the residual is zero and 0 for an empty input.
func SNRResidualC4FM(soft []float32, outer float64) float64 {
	if len(soft) == 0 || outer <= 0 {
		return 0
	}
	inner := outer * c4fmInnerRatio
	rails := [4]float64{-outer, -inner, inner, outer}
	var sigSq, noiseSq float64
	for _, s := range soft {
		x := float64(s)
		bestRail := rails[0]
		best := math.Inf(1)
		for _, r := range rails {
			d := x - r
			if d*d < best {
				best = d * d
				bestRail = r
			}
		}
		sigSq += bestRail * bestRail
		noiseSq += best
	}
	if noiseSq <= 0 {
		return maxSNREstimateDB
	}
	return 10 * math.Log10(sigSq/noiseSq)
}

// SNRResidualConstellation estimates the symbol SNR of a complex constellation
// in dB from the residual about the nearest ideal QPSK point. Signal power is
// the reference radius squared (the RMS modulus); noise power is the mean
// square distance to the assigned ideal point, in the same normalized units.
// Returns maxSNREstimateDB for a zero residual and 0 for an empty input.
func SNRResidualConstellation(points []complex64) float64 {
	evm := EVMConstellation(points)
	if evm <= 0 {
		if len(points) == 0 {
			return 0
		}
		return maxSNREstimateDB
	}
	return SNRFromEVM(evm)
}

// SNRM2M4Constellation estimates the SNR of a constant-modulus complex
// constellation (QPSK / π/4-DQPSK) in dB using the modulation-agnostic
// second/fourth-moment (M2M4) estimator. For a constant-modulus signal in
// AWGN with M2 = E[|r|²] and M4 = E[|r|⁴]:
//
//	S = √(2·M2² − M4),   N = M2 − S,   SNR = S/N.
//
// It needs no decisions, so it cross-checks the decision-directed residual
// estimator: the two should agree on a QPSK stream. It is *not* valid on the
// non-constant-modulus C4FM soft axis (the kurtosis assumption breaks), so
// there is deliberately no C4FM M2M4 variant.
//
// It returns NaN, meaning no measurement, when the points hold no signal it
// can measure: an empty input, non-finite moments, or 2·M2² − M4 ≤ 0. That
// last region is NOISE, not a clean signal: complex Gaussian noise has
// M4 = 2·M2², so a window of it lands on either side of zero, and points on
// one circle (M4 = M2²) can never reach it. This function used to return its
// maximum there, so a P25 CQPSK call measured on an empty channel was stored
// with the best SNR there is (#1496). The web's estimate of the same points
// says "no signal" in this region (constellationSnr in
// web/src/lib/signalQuality.ts). A noise-free input (N = 0) still returns
// maxSNREstimateDB. Callers must treat NaN as "no SNR", never store or
// marshal it as a number (#1492).
func SNRM2M4Constellation(points []complex64) float64 {
	n := len(points)
	if n == 0 {
		return math.NaN()
	}
	var m2, m4 float64
	for _, p := range points {
		pwr := float64(real(p))*float64(real(p)) + float64(imag(p))*float64(imag(p))
		m2 += pwr
		m4 += pwr * pwr
	}
	m2 /= float64(n)
	m4 /= float64(n)
	if math.IsNaN(m2) || math.IsInf(m2, 0) || math.IsNaN(m4) || math.IsInf(m4, 0) || m2 <= 0 {
		return math.NaN()
	}
	disc := 2*m2*m2 - m4
	if disc <= 0 {
		return math.NaN() // noise: no constant-modulus signal to measure
	}
	s := math.Sqrt(disc)
	noise := m2 - s
	if noise <= 0 {
		return maxSNREstimateDB // noise-free: every point on one circle
	}
	return 10 * math.Log10(s/noise)
}
