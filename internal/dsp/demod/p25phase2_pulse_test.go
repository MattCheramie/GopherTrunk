package demod

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// pulseResponse is the pulse's frequency response at hz for a stream at fs,
// by direct DTFT of the taps.
func pulseResponse(taps []float32, hz, fs float64) float64 {
	var sum complex128
	for n, c := range taps {
		sum += complex(float64(c), 0) * cmplx.Exp(complex(0, -2*math.Pi*hz*float64(n)/fs))
	}
	return cmplx.Abs(sum)
}

// TestP25Phase2TransmitPulseIsEquation6 holds the closed-form impulse
// response to the standard's frequency-domain definition (TIA-102.BBAB
// 4.2.1, equation 6): H(f) = (1 + cos(πf/7200))/2 below 7.2 kHz, 0 above.
// The response is computed from the taps, so it checks the derivation, not
// a restatement of it.
func TestP25Phase2TransmitPulseIsEquation6(t *testing.T) {
	for _, sps := range []int{8, 10, 20} {
		fs := float64(sps) * p25Phase2SymbolRate
		taps := P25Phase2TransmitPulse(sps, 8)
		if len(taps) != 8*sps+1 {
			t.Fatalf("sps %d: %d taps, want %d", sps, len(taps), 8*sps+1)
		}
		var energy float64
		for _, c := range taps {
			energy += float64(c) * float64(c)
		}
		if math.Abs(energy-1) > 1e-5 {
			t.Errorf("sps %d: energy %.6f, want 1", sps, energy)
		}
		dc := pulseResponse(taps, 0, fs)
		for _, hz := range []float64{500, 1000, 2000, 3000, 3600, 4000, 5000, 6000, 6600} {
			want := (1 + math.Cos(math.Pi*hz/p25Phase2PulseEdgeHz)) / 2
			got := pulseResponse(taps, hz, fs) / dc
			if math.Abs(got-want) > 0.01 {
				t.Errorf("sps %d, %.0f Hz: |H| %.4f of its 0 Hz value, equation 6 gives %.4f", sps, hz, got, want)
			}
		}
		// Above 7.2 kHz the standard has nothing; an 8-symbol cut leaves
		// a trace of the truncation.
		for _, hz := range []float64{7500, 9000, 12000} {
			if got := pulseResponse(taps, hz, fs) / dc; got > 0.005 {
				t.Errorf("sps %d, %.0f Hz: |H| %.4f of its 0 Hz value, want under 0.005 (equation 6 is 0 above 7.2 kHz)", sps, hz, got)
			}
		}
	}
}

// TestP25Phase2TransmitPulseShape pins the time-domain facts the receive
// filter's documentation rests on: 1/2 of the peak at x = ±1, and 2.7 % of
// the peak at a neighbouring symbol centre, because the pulse is not Nyquist
// at 6000 symbols/s.
func TestP25Phase2TransmitPulseShape(t *testing.T) {
	const sps = 60 // x = 2.4 n / sps, so x = ±1 falls on tap ±25
	taps := P25Phase2TransmitPulse(sps, 8)
	mid := len(taps) / 2
	peak := float64(taps[mid])
	if r := float64(taps[mid+25]) / peak; math.Abs(r-0.5) > 1e-6 {
		t.Errorf("x = 1: %.6f of the peak, want 0.5", r)
	}
	isi := float64(taps[mid+sps]) / peak
	if math.Abs(isi+0.0265) > 0.0005 {
		t.Errorf("neighbouring symbol centre: %.4f of the peak, want -0.0265", isi)
	}
	for i := 1; i <= mid; i++ {
		if taps[mid+i] != taps[mid-i] {
			t.Fatalf("tap %d: %g, tap %d: %g; the pulse is not symmetric", mid+i, taps[mid+i], mid-i, taps[mid-i])
		}
	}
}

// TestModulateP25Phase2CarriesTheStandardDibitMap checks the symbols land
// where ModulateHDQPSKSpec puts them, with the same phase steps: at each
// symbol centre (the filter's delay on) the phase advance from the previous
// symbol is within the interference the pulse allows of the step its dibit
// names.
func TestModulateP25Phase2CarriesTheStandardDibitMap(t *testing.T) {
	const sps, span = 8, 8
	rng := rand.New(rand.NewSource(1))
	dibits := make([]uint8, 400)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	step := map[uint8]float64{0: math.Pi / 4, 1: 3 * math.Pi / 4, 2: -math.Pi / 4, 3: -3 * math.Pi / 4}
	tia := ModulateP25Phase2(dibits, sps, span)
	rrc := ModulateHDQPSKSpec(dibits, sps, span, 0.20)
	if len(tia) != len(rrc) {
		t.Fatalf("%d samples against ModulateHDQPSKSpec's %d", len(tia), len(rrc))
	}
	delay := sps * span / 2
	var worst float64
	for k := span; k < len(dibits)-span; k++ {
		cur, prev := tia[delay+k*sps], tia[delay+(k-1)*sps]
		d := cmplx.Phase(complex128(cur) * cmplx.Conj(complex128(prev)))
		e := math.Remainder(d-step[dibits[k]], 2*math.Pi)
		worst = max(worst, math.Abs(e))
	}
	// Each neighbour carries 2.7 % of a symbol, the next ones less; 15° is
	// a third of the way to the next decision.
	if worst > 15*math.Pi/180 {
		t.Errorf("worst phase step error %.1f°, want under 15°", worst*180/math.Pi)
	}
	t.Logf("worst phase step error %.1f°", worst*180/math.Pi)
}

// TestP25Phase2TransmitPulseIsWiderThanTheOldFixture is why fixtures move
// to the standard's filter: the 0.20 root-raised-cosine the Phase 2 fixtures
// used ends at 3.6 kHz, where a real carrier is 6 dB down with as far again
// to run.
func TestP25Phase2TransmitPulseIsWiderThanTheOldFixture(t *testing.T) {
	const sps = 8
	fs := sps * p25Phase2SymbolRate
	tia := P25Phase2TransmitPulse(sps, 8)
	rrc := filter.RootRaisedCosine(sps, 8, 0.20)
	at := func(taps []float32, hz float64) float64 {
		return 20 * math.Log10(pulseResponse(taps, hz, fs)/pulseResponse(taps, 0, fs))
	}
	if got := at(tia, 5000); got < -15 || got > -12 {
		t.Errorf("TIA pulse at 5 kHz: %.1f dB, want about -13.2 (equation 6)", got)
	}
	if got := at(rrc, 5000); got > -30 {
		t.Errorf("0.20 RRC at 5 kHz: %.1f dB, want far below the TIA pulse", got)
	}
}
