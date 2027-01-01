package iqpower

import (
	"math"
	"math/rand"
	"testing"
)

func TestMeanPowerDbFS(t *testing.T) {
	// A constant unit-magnitude tone has mean |x|² = 1 → 0 dBFS.
	tone := make([]complex64, 1000)
	for i := range tone {
		tone[i] = complex(1, 0)
	}
	if got := MeanPowerDbFS(tone); math.Abs(got) > 1e-6 {
		t.Errorf("MeanPowerDbFS(unit tone) = %v dBFS, want ~0", got)
	}

	// Half-amplitude tone: mean power 0.25 → 10*log10(0.25) ≈ -6.0206 dB.
	half := make([]complex64, 500)
	for i := range half {
		half[i] = complex(0.5, 0)
	}
	if got := MeanPowerDbFS(half); math.Abs(got-(-6.0206)) > 1e-3 {
		t.Errorf("MeanPowerDbFS(half tone) = %v dBFS, want ~-6.02", got)
	}

	// Silence clamps to the epsilon floor, not -Inf.
	silent := make([]complex64, 100)
	floor := 10 * math.Log10(powerEpsilon)
	if got := MeanPowerDbFS(silent); math.Abs(got-floor) > 1e-9 {
		t.Errorf("MeanPowerDbFS(silence) = %v, want clamped floor %v", got, floor)
	}

	// Empty slice also returns the floor instead of NaN.
	if got := MeanPowerDbFS(nil); math.Abs(got-floor) > 1e-9 {
		t.Errorf("MeanPowerDbFS(nil) = %v, want clamped floor %v", got, floor)
	}
}

func TestAccumulatorWindowingAndReset(t *testing.T) {
	var a Accumulator
	if a.Samples() != 0 {
		t.Fatalf("fresh Accumulator Samples() = %d, want 0", a.Samples())
	}

	tone := make([]complex64, 600)
	for i := range tone {
		tone[i] = complex(1, 0)
	}
	a.Add(tone[:200])
	a.Add(tone[200:]) // fold across two calls
	if a.Samples() != 600 {
		t.Errorf("Samples() = %d, want 600", a.Samples())
	}

	dbfs, n := a.MeanDbFSAndReset()
	if n != 600 {
		t.Errorf("drained samples = %d, want 600", n)
	}
	if math.Abs(dbfs) > 1e-6 {
		t.Errorf("windowed mean = %v dBFS, want ~0", dbfs)
	}

	// Reset leaves the accumulator empty.
	if a.Samples() != 0 {
		t.Errorf("after reset Samples() = %d, want 0", a.Samples())
	}
	if _, n := a.MeanDbFSAndReset(); n != 0 {
		t.Errorf("empty drain samples = %d, want 0", n)
	}
}

// BenchmarkAccumulatorAdd is the wideband engine's use: one Airspy-sized
// chunk of the full-rate stream per call.
func BenchmarkAccumulatorAdd(b *testing.B) {
	iq := make([]complex64, 4096)
	for i := range iq {
		iq[i] = complex(float32(i%7)*0.01, float32(i%5)*0.02)
	}
	var a Accumulator
	b.SetBytes(int64(len(iq) * 8))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.Add(iq)
	}
}

// addThroughReceiver is Add as it was before #1321's pass over it: the running
// sum added to through the receiver on every sample. Kept as the reference
// the current loops are held to, bit for bit.
func addThroughReceiver(a *Accumulator, iq []complex64) {
	for _, c := range iq {
		r := float64(real(c))
		i := float64(imag(c))
		a.sumSq += r*r + i*i
	}
	a.n += len(iq)
}

// railCount is the wideband engine's old rail check, as it was written there:
// a second loop over the chunk, comparing in float32.
func railCount(iq []complex64) (n int) {
	const rail = 0.98
	for _, c := range iq {
		r, i := real(c), imag(c)
		if r >= rail || r <= -rail || i >= rail || i <= -rail {
			n++
		}
	}
	return n
}

// TestAddAndAddCountingRailMatchTheOldLoops holds both forms of Add to the
// loop they replaced: the same sum to the last bit over chunks of uneven
// length, and the same rail count, including samples exactly on the rail, one
// float32 step inside it, and on the negative side.
func TestAddAndAddCountingRailMatchTheOldLoops(t *testing.T) {
	const rail = float32(0.98)
	inside := math.Nextafter32(rail, 0)
	edge := []complex64{
		complex(rail, 0), complex(0, rail), complex(-rail, 0), complex(0, -rail),
		complex(inside, inside), complex(-inside, -inside),
		complex(1, 1), complex(-1, 0.5), complex(0, 0),
		complex(rail, -rail), complex(inside, rail),
	}
	rng := rand.New(rand.NewSource(1321))
	var ref, plain, counting Accumulator
	wantRail, gotRail := 0, 0
	for chunk := 0; chunk < 200; chunk++ {
		iq := make([]complex64, rng.Intn(700))
		for i := range iq {
			// Mostly small, as a receiver's noise is, with a share near and
			// past the rail so the count is not trivially zero.
			scale := 0.05
			if rng.Intn(8) == 0 {
				scale = 0.7
			}
			iq[i] = complex(float32(rng.NormFloat64()*scale), float32(rng.NormFloat64()*scale))
		}
		if chunk%10 == 0 {
			iq = append(iq, edge...)
		}
		addThroughReceiver(&ref, iq)
		plain.Add(iq)
		gotRail += counting.AddCountingRail(iq, rail)
		wantRail += railCount(iq)
		if plain.sumSq != ref.sumSq || plain.n != ref.n {
			t.Fatalf("chunk %d: Add sum %v (n %d), the old loop %v (n %d)", chunk, plain.sumSq, plain.n, ref.sumSq, ref.n)
		}
		if counting.sumSq != ref.sumSq || counting.n != ref.n {
			t.Fatalf("chunk %d: AddCountingRail sum %v (n %d), the old loop %v (n %d)", chunk, counting.sumSq, counting.n, ref.sumSq, ref.n)
		}
		if gotRail != wantRail {
			t.Fatalf("chunk %d: %d samples counted at the rail, the old loop counts %d", chunk, gotRail, wantRail)
		}
	}
	if wantRail < 100 {
		t.Fatalf("the fixture put only %d samples at the rail; the count is not being tested", wantRail)
	}
	// The edge set alone: eight have a component on or past the rail, three
	// (two a float32 step inside it, and zero) have none.
	var a Accumulator
	if got := a.AddCountingRail(edge, rail); got != 8 {
		t.Errorf("edge samples at the rail = %d, want 8", got)
	}
}

// BenchmarkAccumulatorAddCountingRail is the wideband engine's whole input
// metering: power and the rail count in one pass.
func BenchmarkAccumulatorAddCountingRail(b *testing.B) {
	iq := make([]complex64, 4096)
	for i := range iq {
		iq[i] = complex(float32(i%7)*0.01, float32(i%5)*0.02)
	}
	var a Accumulator
	b.SetBytes(int64(len(iq) * 8))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.AddCountingRail(iq, 0.98)
	}
}

// BenchmarkOldInputMetering is the two loops the engine ran before: the sum
// through the receiver, then the rail count.
func BenchmarkOldInputMetering(b *testing.B) {
	iq := make([]complex64, 4096)
	for i := range iq {
		iq[i] = complex(float32(i%7)*0.01, float32(i%5)*0.02)
	}
	var a Accumulator
	n := 0
	b.SetBytes(int64(len(iq) * 8))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		addThroughReceiver(&a, iq)
		n += railCount(iq)
	}
	_ = n
}
