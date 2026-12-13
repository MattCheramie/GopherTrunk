package sync

import (
	"math"
	"testing"
)

// TestQPSKCostasSurvivesANonFiniteSymbol: one NaN symbol used to put NaN into
// the loop's frequency and phase integrators, where it stayed: every symbol
// after it was de-rotated by a NaN phase and came out NaN, for the rest of the
// stream (the P25 CQPSK voice chain has no reset, so for the rest of the call;
// issue #1492). A symbol that is not finite now carries no error, and the loop
// goes on tracking.
func TestQPSKCostasSurvivesANonFiniteSymbol(t *testing.T) {
	const baud = 4800.0
	const offsetHz = 300.0
	deltas := [4]float64{math.Pi / 4, 3 * math.Pi / 4, -3 * math.Pi / 4, -math.Pi / 4}
	rot := 2 * math.Pi * offsetHz / baud
	nan := float32(math.NaN())
	inf := float32(math.Inf(1))

	c := NewQPSKCostas(baud, 120, 0.707)
	var absPhase, carrier float64
	seed := uint32(12345)
	const n = 9000
	var sum float64
	var cnt int
	for i := 0; i < n; i++ {
		seed = seed*1664525 + 1013904223
		absPhase += deltas[(seed>>16)&3]
		carrier += rot
		ph := absPhase + carrier
		sym := complex(float32(math.Cos(ph)), float32(math.Sin(ph)))
		switch i {
		case 4000:
			sym = complex(nan, nan)
		case 4500:
			sym = complex(inf, 0)
		case 5000:
			// So large that the loop's own products overflow float32.
			sym = complex(real(sym)*3e38, imag(sym)*3e38)
		}
		out := c.Update(sym)
		if i > 5002 {
			if math.IsNaN(float64(real(out))) || math.IsNaN(float64(imag(out))) {
				t.Fatalf("symbol %d: output %v, the loop never recovered from a non-finite symbol", i, out)
			}
		}
		if i >= n-1000 {
			sum += c.OffsetHz()
			cnt++
		}
	}
	if got := sum / float64(cnt); math.IsNaN(got) || math.Abs(got-offsetHz) > 15 {
		t.Errorf("loop reads %.1f Hz after the non-finite symbols, want %.0f Hz", got, offsetHz)
	}
}
