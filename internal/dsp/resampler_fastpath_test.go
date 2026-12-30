package dsp

import (
	"math/rand"
	"testing"
)

// refResampler is the pre-#1321 phase-by-phase commutator walk with a plain
// ring-buffer history, kept verbatim as the reference the fast path must match
// bit for bit.
type refResampler struct {
	L, M     int
	branches [][]float32
	hist     []complex64
	histPos  int
	branchN  int
	idx      int
	mCount   int
}

func newRefResampler(r *Resampler) *refResampler {
	return &refResampler{L: r.L, M: r.M, branches: r.branches, branchN: r.branchN, hist: make([]complex64, r.branchN)}
}

func (r *refResampler) process(dst, src []complex64) []complex64 {
	dst = dst[:0]
	for _, x := range src {
		r.hist[r.histPos] = x
		r.histPos++
		if r.histPos == r.branchN {
			r.histPos = 0
		}
		for p := 0; p < r.L; p++ {
			if r.mCount == 0 {
				dst = append(dst, r.computeBranch(r.idx))
			}
			r.idx++
			if r.idx == r.L {
				r.idx = 0
			}
			r.mCount++
			if r.mCount == r.M {
				r.mCount = 0
			}
		}
	}
	return dst
}

func (r *refResampler) computeBranch(b int) complex64 {
	row := r.branches[b]
	var accI, accQ float32
	idx := r.histPos - 1
	if idx < 0 {
		idx = r.branchN - 1
	}
	for k := 0; k < r.branchN; k++ {
		s := r.hist[idx]
		h := row[k]
		accI += h * real(s)
		accQ += h * imag(s)
		idx--
		if idx < 0 {
			idx = r.branchN - 1
		}
	}
	return complex(accI, accQ)
}

// TestResamplerFastPathMatchesReference pins the #1321 resampler fast path
// (visit only the phases that emit, mirrored history) to the phase-by-phase
// walk it replaced: identical outputs, bit for bit, across decimating,
// interpolating and mixed ratios and across odd chunk boundaries.
func TestResamplerFastPathMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, c := range []struct{ L, M, taps int }{
		{6, 125, 250}, // 3 MS/s → 144 kHz TETRA tap
		{1, 4, 48},    // shared decimate-by-4
		{24, 125, 63}, // 750 kHz → 144 kHz
		{1, 50, 600},  // 2.4 MS/s → 48 kHz
		{3, 2, 16},    // interpolating
		{5, 7, 12},    // mixed
		{1, 1, 8},     // unity
	} {
		fast := NewResampler(c.L, c.M, c.taps, 7.0)
		ref := newRefResampler(fast)
		var fastOut, refOut []complex64
		for chunk := 0; chunk < 40; chunk++ {
			n := 1 + rng.Intn(1500)
			src := make([]complex64, n)
			for i := range src {
				src[i] = complex(float32(rng.NormFloat64()), float32(rng.NormFloat64()))
			}
			fastOut = append(fastOut, fast.Process(nil, src)...)
			refOut = append(refOut, ref.process(nil, src)...)
		}
		if len(fastOut) != len(refOut) {
			t.Fatalf("L/M %d/%d: fast %d outputs, reference %d", c.L, c.M, len(fastOut), len(refOut))
		}
		for i := range fastOut {
			if fastOut[i] != refOut[i] {
				t.Fatalf("L/M %d/%d: output %d differs: fast %v reference %v", c.L, c.M, i, fastOut[i], refOut[i])
			}
		}
		if len(fastOut) == 0 {
			t.Fatalf("L/M %d/%d: no output", c.L, c.M)
		}
	}
}

// TestResamplerBlocksAndChunksMatchReference covers what the four-at-a-time
// path adds to the fast path: outputs grouped in fours with a remainder,
// input split into blocks inside Process (chunks longer than one block and
// longer than several), chunks shorter than the filter, one-sample chunks,
// a one-tap filter, and a Reset in mid-stream. Every output must equal the
// phase-by-phase walk's, bit for bit, and a stream cut into chunks any other
// way must give the same output.
func TestResamplerBlocksAndChunksMatchReference(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	noise := func(n int) []complex64 {
		src := make([]complex64, n)
		for i := range src {
			src[i] = complex(float32(rng.NormFloat64()), float32(rng.NormFloat64()))
		}
		return src
	}
	for _, c := range []struct{ L, M, taps int }{
		{1, 8, 96},    // the shared decimator ahead of 3 MS/s TETRA taps
		{48, 125, 12}, // 375 kHz → 144 kHz behind it
		{6, 125, 250}, // 3 MS/s → 144 kHz in one step
		{1, 1, 1},     // a one-tap filter: no history at all
		{7, 3, 5},     // interpolating: several outputs per input
		{1, 5000, 3},  // an output every 5000 inputs, across blocks
		{2, 3, 4000},  // a filter longer than a block
	} {
		for _, sizes := range [][]int{
			{1}, {2}, {3}, {5}, {4}, {7, 1, 1, 2},
			{resamplerBlock - 1}, {resamplerBlock}, {resamplerBlock + 1},
			{3*resamplerBlock + 17, 1, 40},
		} {
			fast := NewResampler(c.L, c.M, c.taps, 7.0)
			whole := NewResampler(c.L, c.M, c.taps, 7.0)
			ref := newRefResampler(fast)
			var fastOut, refOut, all []complex64
			total := 0
			for k := 0; total < 4*resamplerBlock+5000; k++ {
				src := noise(sizes[k%len(sizes)])
				total += len(src)
				all = append(all, src...)
				fastOut = append(fastOut, fast.Process(nil, src)...)
				refOut = append(refOut, ref.process(nil, src)...)
			}
			wholeOut := whole.Process(nil, all)
			if len(fastOut) != len(refOut) || len(wholeOut) != len(refOut) {
				t.Fatalf("L/M %d/%d taps %d chunks %v: %d outputs, reference %d, one call %d",
					c.L, c.M, c.taps, sizes, len(fastOut), len(refOut), len(wholeOut))
			}
			for i := range refOut {
				if fastOut[i] != refOut[i] || wholeOut[i] != refOut[i] {
					t.Fatalf("L/M %d/%d taps %d chunks %v: output %d: chunked %v, one call %v, reference %v",
						c.L, c.M, c.taps, sizes, i, fastOut[i], wholeOut[i], refOut[i])
				}
			}
			if len(refOut) == 0 {
				t.Fatalf("L/M %d/%d taps %d: no output", c.L, c.M, c.taps)
			}
		}
	}

	// Reset in mid-stream: the stream after it equals a fresh resampler's.
	a := NewResampler(6, 125, 250, 7.0)
	a.Process(nil, noise(3333))
	a.Reset()
	b := NewResampler(6, 125, 250, 7.0)
	src := noise(9000)
	got, want := a.Process(nil, src), b.Process(nil, src)
	if len(got) != len(want) {
		t.Fatalf("after Reset: %d outputs, a fresh resampler gives %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("after Reset: output %d is %v, a fresh resampler gives %v", i, got[i], want[i])
		}
	}
}

// TestSkipInputsMatchesTheWalk holds the skip-ahead distance to the walk it
// stands in for: from every decimation count, step the count by L per input
// sample and count the samples that pass before one with an output due.
func TestSkipInputsMatchesTheWalk(t *testing.T) {
	for _, c := range []struct{ L, M int }{
		{1, 8}, {6, 125}, {48, 125}, {1, 1}, {7, 3}, {5, 7}, {3, 2}, {64, 8192}, {2, 3}, {63, 64},
	} {
		for m := 1; m < c.M; m++ {
			want := 0
			for cur := m; cur != 0 && c.M-cur >= c.L; cur = (cur + c.L) % c.M {
				want++
			}
			if got := skipInputs(c.L, c.M, m); got != want {
				t.Fatalf("L/M %d/%d from count %d: skip %d, the walk passes %d", c.L, c.M, m, got, want)
			}
		}
	}
}

// TestResamplerReusesDst: an output slice handed back in is reused, and the
// source is never written to.
func TestResamplerReusesDst(t *testing.T) {
	r := NewResampler(1, 8, 96, 7.0)
	src := make([]complex64, 4096)
	for i := range src {
		src[i] = complex(float32(i%13), float32(i%5))
	}
	keep := append([]complex64(nil), src...)
	dst := r.Process(nil, src)
	first := &dst[0]
	dst = r.Process(dst, src)
	if &dst[0] != first {
		t.Error("a dst with enough capacity was not reused")
	}
	for i := range src {
		if src[i] != keep[i] {
			t.Fatalf("Process wrote to its source at %d", i)
		}
	}
}

// BenchmarkResamplerSharedDecimatorAt3MSps is the stage every wideband tap
// sits behind at 3 MS/s with TETRA taps: decimate by 8 through 96 taps.
func BenchmarkResamplerSharedDecimatorAt3MSps(b *testing.B) {
	r := NewResampler(1, 8, 96, 7.0)
	src := make([]complex64, 30_000)
	for i := range src {
		src[i] = complex(float32(i%7)*0.1, float32(i%5)*0.1)
	}
	var dst []complex64
	b.SetBytes(int64(len(src) * 8))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst = r.Process(dst, src)
	}
}

// BenchmarkResamplerTETRATapAt3MSps is the per-tap cost the Airspy Mini / Pi 4
// report hinges on: a 144 kHz tap resampled straight off 3 MS/s (#1321).
func BenchmarkResamplerTETRATapAt3MSps(b *testing.B) {
	r := NewResampler(6, 125, 250, 7.0)
	src := make([]complex64, 30_000)
	for i := range src {
		src[i] = complex(float32(i%7)*0.1, float32(i%5)*0.1)
	}
	var dst []complex64
	b.SetBytes(int64(len(src) * 8))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst = r.Process(dst, src)
	}
}
