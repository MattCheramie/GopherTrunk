package siglab

import (
	"encoding/json"
	"math"
	"math/rand"
	"strings"
	"testing"
)

func snrDB(v float64) *float64 { return &v }

// noiseConstellation is demodWarmupSkip+n points of complex Gaussian noise
// whose analysed window lies where the moment SNR estimator has no answer
// (2·M2² − M4 ≤ 0); the first seed that gives one is used.
func noiseConstellation(t *testing.T, n int) []complex64 {
	t.Helper()
	for seed := int64(1); seed <= 50; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		pts := make([]complex64, demodWarmupSkip+n)
		for i := range pts {
			pts[i] = complex(float32(rnd.NormFloat64()*0.4), float32(rnd.NormFloat64()*0.4))
		}
		var m2, m4 float64
		for _, p := range pts[demodWarmupSkip:] {
			pw := float64(real(p))*float64(real(p)) + float64(imag(p))*float64(imag(p))
			m2 += pw
			m4 += pw * pw
		}
		m2, m4 = m2/float64(n), m4/float64(n)
		if 2*m2*m2-m4 <= 0 {
			return pts
		}
	}
	t.Fatal("no seed in 1..50 gave a noise window in the estimator's no-answer region")
	return nil
}

// TestDemodMetricsOnNoiseHaveNoSNR: siglab's CQPSK report on symbols that
// are noise used to print the estimator's noise-free maximum, "SNR≈99.0 dB",
// beside an EVM that said the opposite (#1496). The SNR is now absent: null in
// the JSON report, "no SNR" in the text one, and the EVM is still reported.
func TestDemodMetricsOnNoiseHaveNoSNR(t *testing.T) {
	a := &analyzer{constBuf: noiseConstellation(t, 4000)}
	dm := a.demodMetrics(0)
	if dm == nil {
		t.Fatal("no DemodMetrics for 4000 constellation points")
	}
	if dm.SNREstimateDB != nil {
		t.Errorf("SNR = %.1f dB on noise, want none", *dm.SNREstimateDB)
	}
	if math.IsNaN(dm.EVMPct) || math.IsInf(dm.EVMPct, 0) || dm.EVMPct <= 0 {
		t.Errorf("EVM = %v, want a finite, positive figure", dm.EVMPct)
	}
	if got := dm.SNRText(); !strings.HasPrefix(got, "no SNR") {
		t.Errorf("SNRText = %q, want it to say there is none", got)
	}
	b, err := json.Marshal(dm)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if js := string(b); !strings.Contains(js, `"snr_estimate_db":null`) {
		field := js
		if i := strings.Index(js, `"snr_estimate_db"`); i >= 0 {
			field = js[i:min(len(js), i+30)]
		}
		t.Errorf("JSON has %s, want snr_estimate_db null", field)
	}
}

// TestCapSNRNoMeasurement: NaN, an estimator's "no measurement", becomes no
// value; infinities are still capped to the JSON-safe ceiling.
func TestCapSNRNoMeasurement(t *testing.T) {
	if got := (&DemodMetrics{SNREstimateDB: snrDB(19.7)}).SNRText(); got != "SNR≈19.7 dB" {
		t.Errorf("SNRText = %q, want the report's usual SNR≈19.7 dB", got)
	}
	if p := capSNR(math.NaN()); p != nil {
		t.Errorf("capSNR(NaN) = %v, want nil", *p)
	}
	for _, tc := range []struct{ in, want float64 }{
		{math.Inf(1), demodSNRCapDB},
		{math.Inf(-1), -demodSNRCapDB},
		{150, demodSNRCapDB},
		{12.5, 12.5},
	} {
		if p := capSNR(tc.in); p == nil || *p != tc.want {
			t.Errorf("capSNR(%v) = %v, want %v", tc.in, p, tc.want)
		}
	}
}

// TestVerdictOnNoiseSaysNoSignal: a required SNR fails, saying why, and the
// no-lock diagnosis names an empty tune offset rather than a figure.
func TestVerdictOnNoiseSaysNoSignal(t *testing.T) {
	r := &Result{
		Symbols: 48000,
		Signal:  &SignalQuality{Demod: &DemodMetrics{Modulation: "cqpsk", EVMPct: 70}},
		Detail:  &P25P1Detail{CCStats: &CCStatsBreakdown{}},
	}
	v := evaluateAcceptance(r, &Acceptance{MinSNRdB: 10})
	if v.Pass {
		t.Fatal("a required SNR passed with no SNR measured")
	}
	if len(v.Failures) != 1 || !strings.Contains(v.Failures[0], "noise") {
		t.Errorf("failures = %v, want one naming noise", v.Failures)
	}
	if got := classifyNoLockReason(r); !strings.Contains(got, "read as noise") {
		t.Errorf("no-lock reason = %q, want it to say the symbols read as noise", got)
	}
}
