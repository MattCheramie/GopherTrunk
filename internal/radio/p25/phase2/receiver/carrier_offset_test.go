package receiver

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
)

// The H-DQPSK phase steps are ±π/4 and ±3π/4. The receiver used to model
// them as π/8 + k·π/2, so its carrier loop locked holding a π/8-per-symbol
// ramp, 375 Hz (π/8 at 6000 baud) above the carrier. Decode still worked.
// CarrierOffsetHz read 375 Hz high until issue #1438 subtracted it from the
// report, and the loop's acquisition range sat off center (true offsets
// −1125..+375 Hz instead of ±750 Hz).

// runOffset runs the production receiver options (the voice chain's: soft
// path, Gardner gain 0.005, timing acquisition armed) over iq in 655-sample
// chunks and returns the dibits and the carrier estimate averaged over the
// second half of the stream.
func runOffset(iq []complex64) ([]uint8, float64) {
	var dibits []uint8
	rx := New(Options{SampleRateHz: 48_000, ClockMode: ClockGardner, GardnerGain: 0.005,
		SoftDecision: true,
		SoftSink:     func(d []uint8, _ []complex64, _ int) { dibits = append(dibits, d...) }})
	rx.ArmTimingAcquisition()
	var sum float64
	var n int
	for i := 0; i < len(iq); i += 655 {
		rx.Process(iq[i:min(i+655, len(iq))])
		if i >= len(iq)/2 {
			sum += rx.CarrierOffsetHz()
			n++
		}
	}
	return dibits, sum / float64(n)
}

func TestCarrierOffsetReadsTheTrueOffset(t *testing.T) {
	const tol = 10.0 // Hz; measured error 0.0 at every offset below
	tx := pseudoRandomDibits(18_000, 0xE17)
	for _, off := range []float64{-600, -300, 0, 300, 600} {
		iq, _ := makeP2HDQPSKIQWithOffset(tx, off, 48_000)
		rxd, got := runOffset(iq)
		ser := bestTailSER(tx, rxd, 1000)
		t.Logf("offset %+5.0f Hz: CarrierOffsetHz %+7.1f, tail SER %.4f", off, got, ser)
		if math.Abs(got-off) > tol {
			t.Errorf("offset %+.0f Hz: CarrierOffsetHz = %+.1f, want within %.0f Hz", off, got, tol)
		}
		if ser > 0.001 {
			t.Errorf("offset %+.0f Hz: tail SER %.4f", off, ser)
		}
	}
}

// Until the coarse seed has a window it accepts, the Costas loop acquires
// alone. Its unambiguous range is ±SymbolRate/8 = ±750 Hz around the lock point; with
// the old lock point the range was −1125..+375 Hz, so +600 Hz decoded nothing
// there while −600 Hz did.
func TestCostasAcquisitionRangeIsCentered(t *testing.T) {
	tx := pseudoRandomDibits(480, 0xE17) // 3840 samples: the seed never fires
	for _, off := range []float64{-600, 600} {
		iq, _ := makeP2HDQPSKIQWithOffset(tx, off, 48_000)
		rxd, _ := runOffset(iq)
		ser := bestTailSER(tx, rxd, 200)
		t.Logf("offset %+5.0f Hz, pre-seed: tail SER %.4f", off, ser)
		if ser > 0.01 {
			t.Errorf("offset %+.0f Hz: pre-seed tail SER %.4f, want ~0", off, ser)
		}
	}
}

// dataAidedOffsetHz estimates the carrier offset of iq without the carrier
// loop or the data spectrum: it remodulates the receiver's dibits with the
// standard map, aligns each 1024-sample block of iq to them, and reads the
// frequency from the lag-128 product of iq·conj(remodulated) inside the
// blocks that correlate. Unambiguous to ±187 Hz.
func dataAidedOffsetHz(iq []complex64, dibits []uint8) (hz float64, blocks int) {
	s := demod.ModulateHDQPSKSpec(dibits, 8, PulseSpanSymbols, RolloffAlpha)
	const blk, sub, lag = 1024, 128, 128
	w := func(i, j int) complex128 {
		return complex128(iq[i]) * cmplx.Conj(complex128(s[j]))
	}
	prev, first := 0, true
	var acc complex128
	for b0 := 0; b0+blk <= len(s); b0 += blk {
		lo, hi := prev-300, prev+300
		if first {
			lo, hi = -2000, 2000
		}
		best, bestD := 0.0, 0
		for d := lo; d <= hi; d++ {
			if b0+d < 0 || b0+d+blk > len(iq) {
				continue
			}
			var m float64 // non-coherent over sub-blocks: robust to the offset
			for sb := 0; sb < blk; sb += sub {
				var z complex128
				for n := sb; n < sb+sub; n++ {
					z += w(b0+d+n, b0+n)
				}
				m += cmplx.Abs(z)
			}
			if m > best {
				best, bestD = m, d
			}
		}
		var er, es float64
		for n := 0; n < blk; n++ {
			er += real(complex128(iq[b0+bestD+n]) * cmplx.Conj(complex128(iq[b0+bestD+n])))
			es += real(complex128(s[b0+n]) * cmplx.Conj(complex128(s[b0+n])))
		}
		if best/math.Sqrt(er*es) < 0.7 {
			continue
		}
		prev, first = bestD, false
		for n := 0; n+lag < blk; n++ {
			acc += w(b0+bestD+n+lag, b0+n+lag) * cmplx.Conj(w(b0+bestD+n, b0+n))
		}
		blocks++
	}
	return cmplx.Phase(acc) * 48_000 / (2 * math.Pi * lag), blocks
}

// On the real Phase 2 carrier (mmrPhase2Fixture, from samples/mmr/mmr-s9-1)
// the receiver's estimate must agree with the data-aided one. Measured: the
// data-aided estimate +43.8 Hz, the receiver +44.0 Hz (it read +418.9 Hz
// before the constellation was corrected). The data-aided estimate repeats
// every 375 Hz, which is the size of that error, so by itself it could not
// say which of the two readings is the carrier. The nine-file check through
// the control-channel pipeline in ccdecoder settles that against the centre
// of the carrier's spectrum.
func TestCarrierOffsetMatchesDataAidedEstimateRealAir(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	dibits, got := runOffset(iq)
	want, blocks := dataAidedOffsetHz(iq, dibits)
	t.Logf("CarrierOffsetHz %+.1f Hz, data-aided %+.1f Hz over %d blocks", got, want, blocks)
	if blocks < 30 {
		t.Fatalf("data-aided estimate used only %d blocks", blocks)
	}
	if math.Abs(got-want) > 10 {
		t.Errorf("CarrierOffsetHz = %+.1f Hz, data-aided estimate %+.1f Hz: want within 10 Hz", got, want)
	}
	// The signalling decode must not lose anything to the change.
	pdus, _, _ := decodeMMRSignalling(iq, true)
	if len(pdus) < mmrFixtureSignallingPDUs {
		t.Errorf("%d signalling PDUs decoded, want at least %d", len(pdus), mmrFixtureSignallingPDUs)
	}
}

// mmrFixtureSignallingPDUs is what decodeMMRSignalling(soft) decodes from
// mmrPhase2Fixture, before and after the constellation fix.
const mmrFixtureSignallingPDUs = 6

// The same on real air. The coarse seed's multipath gate turns away every
// window of a carrier this noisy, so the loop is on its own: with noise at
// the carrier's power (12 draws), the real MMR carrier moved 400 Hz down
// decodes 60 signalling bursts and moved 400 Hz up decodes 50. With the old
// lock point the same draws gave 67 and 0.
func TestRealAirWeakCarrierAcquiresEitherSideOfCenter(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	var p float64
	for _, x := range iq {
		p += float64(real(x)*real(x) + imag(x)*imag(x))
	}
	sd := math.Sqrt(p / float64(len(iq)) / 2) // noise power = carrier power
	for _, shift := range []float64{-400, 400} {
		var n int
		for seed := int64(0); seed < 12; seed++ {
			r := rand.New(rand.NewSource(seed))
			noisy := make([]complex64, len(iq))
			for i, x := range iq {
				sn, cs := math.Sincos(2 * math.Pi * shift * float64(i) / 48_000)
				x = complex64(complex128(x) * complex(cs, sn))
				noisy[i] = x + complex(float32(r.NormFloat64()*sd), float32(r.NormFloat64()*sd))
			}
			pdus, _, _ := decodeMMRSignalling(noisy, true)
			n += len(pdus)
		}
		t.Logf("carrier moved %+.0f Hz, noise at 0 dB: %d signalling bursts", shift, n)
		if n < 30 {
			t.Errorf("carrier moved %+.0f Hz: %d signalling bursts over 12 noise draws, want at least 30", shift, n)
		}
	}
}
