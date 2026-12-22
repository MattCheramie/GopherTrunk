package espsdr

import (
	"math/cmplx"
	"math/rand/v2"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// TestHalfbandIsTheFilterDecimated: fed in odd-sized pieces, the half-band
// decimator gives what convolving with the whole 39-tap filter and keeping
// every second sample gives.
func TestHalfbandIsTheFilterDecimated(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	in := make([]complex64, 5000)
	for i := range in {
		in[i] = complex(float32(rng.NormFloat64()), float32(rng.NormFloat64()))
	}
	proto := filter.LowpassKaiser(halfbandTaps, 0.25, halfbandBeta)
	mid := (len(proto) - 1) / 2
	at := func(n int) complex128 {
		if n < 0 || n >= len(in) {
			return 0
		}
		return complex128(in[n])
	}
	f := newHalfband()
	var got []complex64
	for i := 0; i < len(in); {
		n := min(len(in)-i, 1+rng.IntN(700))
		got = f.process(got, in[i:i+n])
		i += n
	}
	if len(got) < len(in)/2-halfbandReach {
		t.Fatalf("%d outputs from %d inputs", len(got), len(in))
	}
	for k, y := range got {
		// Output k is centred on input 2k: the filter's delay is its
		// centre tap.
		var want complex128
		for j, tap := range proto {
			want += complex(float64(tap), 0) * at(2*k-(j-mid))
		}
		if d := cmplx.Abs(complex128(y) - want); d > 1e-4 {
			t.Fatalf("output %d: %v, want %v", k, y, want)
		}
	}
	if s := proto[mid+2]; s > 1e-6 || s < -1e-6 {
		t.Errorf("tap two from the centre is %g: not a half-band filter", s)
	}
}
