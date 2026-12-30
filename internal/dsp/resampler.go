package dsp

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// NearRatio returns the fraction l/m nearest x among its continued-fraction
// convergents with both terms at most limit: the L and M of a Resampler that
// changes a rate by x. A ratio of two whole numbers within the limit comes
// back exactly, so a whole-number SDR rate divided by a whole number is
// brought to a whole number of samples per symbol with no rate error left
// over (issue #1438).
func NearRatio(x float64, limit int) (l, m int) {
	h0, h1 := 0, 1
	k0, k1 := 1, 0
	v := x
	for range 64 {
		a := math.Floor(v)
		if a > float64(limit) {
			break
		}
		h2, k2 := int(a)*h1+h0, int(a)*k1+k0
		if h2 > limit || k2 > limit {
			break
		}
		h0, h1, k0, k1 = h1, h2, k1, k2
		frac := v - a
		if frac < 1e-12 {
			break
		}
		v = 1 / frac
	}
	if h1 < 1 || k1 < 1 {
		return 1, 1
	}
	return h1, k1
}

// Resampler is a polyphase rational resampler with rate L/M. It interpolates
// by L (using polyphase branches of an LPF) and decimates by M.
type Resampler struct {
	L, M     int
	branches [][]float32 // length L; each branch is a phase of the prototype
	// rbranches is branches with every row reversed (rbranches[b][j] =
	// branches[b][branchN-1-j]), so an output is a dot product over a
	// window of samples in arrival order.
	rbranches [][]float32
	// work is a linear buffer: the branchN-1 samples that came before the
	// block being processed, then the block. Input i of the block has its
	// window at work[i : i+branchN], oldest sample first, with no wrap, so
	// the windows of several outputs can be walked side by side (dot4).
	work []complex64
	// skip[m], for a decimation count m in 1..L, is how many input samples
	// pass before the next one an output is due at (see processBlock).
	skip    []int
	branchN int // taps per branch
	idx     int // commutator state (0..L-1)
	mCount  int // decimator state (0..M-1)
}

// resamplerBlock is how many input samples Process handles per pass over the
// work buffer: large enough that the copy into it is noise beside the dot
// products, small enough to stay in the cache.
const resamplerBlock = 2048

// NewResampler builds a resampler with rate L/M using a Kaiser-window LPF
// of total length tapsPerBranch*L. Cutoff is min(0.5/L, 0.5/M) so that the
// filter rejects images and aliases for both interpolation and decimation.
func NewResampler(L, M, tapsPerBranch int, beta float64) *Resampler {
	if L <= 0 || M <= 0 || tapsPerBranch <= 0 {
		panic("resampler: L, M, tapsPerBranch must be positive")
	}
	N := tapsPerBranch * L
	if N%2 == 0 {
		N++
	}
	cutoff := 0.5 / float64(maxInt(L, M))
	proto := filter.LowpassKaiser(N, cutoff, beta)
	// Compensate for interpolator gain loss of 1/L.
	for i := range proto {
		proto[i] *= float32(L)
	}
	branches := make([][]float32, L)
	taps := (len(proto) + L - 1) / L
	for b := 0; b < L; b++ {
		row := make([]float32, taps)
		for k := 0; k < taps; k++ {
			j := k*L + b
			if j < len(proto) {
				row[k] = proto[j]
			}
		}
		branches[b] = row
	}
	rbranches := make([][]float32, L)
	for b, row := range branches {
		rr := make([]float32, taps)
		for j := range rr {
			rr[j] = row[taps-1-j]
		}
		rbranches[b] = rr
	}
	skip := make([]int, L+1)
	for m := 1; m <= L; m++ {
		skip[m] = skipInputs(L, M, m)
	}
	return &Resampler{
		L: L, M: M,
		branches:  branches,
		rbranches: rbranches,
		skip:      skip,
		branchN:   taps,
		work:      make([]complex64, taps-1+resamplerBlock),
	}
}

// skipInputs is how many input samples, starting with the one whose
// decimation count is m (m != 0), go by with no output due. The count rises
// by L per input sample and an output is due once it is within L of M (or
// reaches it), so that is the whole number of steps of L that fit in M - m.
// It is 0 when an output is due at this sample already, which is every
// sample when L >= M.
func skipInputs(L, M, m int) int {
	if M-m < L {
		return 0
	}
	return (M - m) / L
}

// Process consumes len(src) input samples and returns approximately
// len(src)*L/M output samples. dst is reused if it has capacity.
//
// Each input sample advances the commutator by L phases; an output is due at
// every phase whose running decimation count is a multiple of M. The loop
// visits only those phases — for a decimating ratio (M ≫ L, the wideband DDC
// case: 6/125 for a 144 kHz tap off 3 MS/s) that is usually none — instead of
// stepping through all L phases per input sample, which used to cost as much
// as the filter itself.
//
// Outputs are computed four at a time (dot4). One output is a single running
// sum per component, each add waiting for the one before it, so a lone dot
// product runs at the speed of a float add's latency, not at the rate the
// processor can multiply. Four outputs side by side are eight independent
// sums. Every output is still its own sum over its own taps in the original
// order: the outputs, their order and their values are identical, bit for
// bit, to the phase-by-phase walk (pinned by
// TestResamplerFastPathMatchesReference).
func (r *Resampler) Process(dst, src []complex64) []complex64 {
	if cap(dst) < len(src)*r.L/r.M+8 {
		dst = make([]complex64, 0, len(src)*r.L/r.M+8)
	} else {
		dst = dst[:0]
	}
	keep := r.branchN - 1
	for len(src) > 0 {
		n := len(src)
		if n > resamplerBlock {
			n = resamplerBlock
		}
		work := r.work[:keep+n]
		copy(work[keep:], src[:n])
		dst = r.processBlock(dst, work, n)
		// The last branchN-1 samples are the history of the next block.
		copy(work[:keep], work[n:])
		src = src[n:]
	}
	return dst
}

// processBlock emits the outputs due for the n input samples at the end of
// work (see Resampler.work).
func (r *Resampler) processBlock(dst, work []complex64, n int) []complex64 {
	L, M, N := r.L, r.M, r.branchN
	rb := r.rbranches
	mCount := r.mCount
	// The decimation count moves by L per input sample, reduced mod M.
	step := L % M
	var (
		pendB [4]int // branch of each output waiting for its group of four
		pendI [4]int // and the input sample it is due at
		np    int
	)
	for i := 0; i < n; i++ {
		// A decimating ratio has no output due at most input samples: step
		// over those in one go instead of visiting each. After an output the
		// count is at most L, so the distance comes from a table; anywhere
		// else (the first samples of a block that began in mid-skip) it is
		// worked out.
		if mCount != 0 {
			t := 0
			if mCount <= L {
				t = r.skip[mCount]
			} else {
				t = skipInputs(L, M, mCount)
			}
			if t > 0 {
				if left := n - i; t > left {
					t = left
				}
				// t steps of L from mCount land at most on M itself.
				if mCount += t * L; mCount == M {
					mCount = 0
				}
				if i += t; i == n {
					break
				}
			}
		}
		// Phases s = 0..L-1 of this input sample; an output falls on every s
		// with (mCount + s) % M == 0, computed from branch (idx + s) % L.
		s := 0
		if mCount != 0 {
			s = M - mCount
		}
		for ; s < L; s += M {
			b := r.idx + s
			if b >= L {
				b -= L
			}
			pendB[np], pendI[np] = b, i
			np++
			if np == 4 {
				o0, o1, o2, o3 := dot4(
					rb[pendB[0]], rb[pendB[1]], rb[pendB[2]], rb[pendB[3]],
					work[pendI[0]:pendI[0]+N], work[pendI[1]:pendI[1]+N],
					work[pendI[2]:pendI[2]+N], work[pendI[3]:pendI[3]+N])
				dst = append(dst, o0, o1, o2, o3)
				np = 0
			}
		}
		// Advance the commutator by the L phases just consumed. idx moves by
		// L ≡ 0 (mod L), so only the decimation count changes.
		if mCount += step; mCount >= M {
			mCount -= M
		}
	}
	for q := 0; q < np; q++ {
		dst = append(dst, dot1(rb[pendB[q]], work[pendI[q]:pendI[q]+N]))
	}
	r.mCount = mCount
	return dst
}

// dot1 is one output: the dot product of a reversed branch with its window,
// newest sample first (j descending), which is the order of the products in
// the ring-buffer walk this replaced.
func dot1(h []float32, w []complex64) complex64 {
	w = w[:len(h)]
	var accI, accQ float32
	for j := len(h) - 1; j >= 0; j-- {
		c, s := h[j], w[j]
		accI += c * real(s)
		accQ += c * imag(s)
	}
	return complex(accI, accQ)
}

// dot4 is four dot1s sharing one loop. Each output keeps its own two running
// sums and its own order of products, so each result is exactly dot1's; the
// loop only lets the processor advance eight sums at once.
func dot4(h0, h1, h2, h3 []float32, w0, w1, w2, w3 []complex64) (complex64, complex64, complex64, complex64) {
	n := len(h0)
	h1, h2, h3 = h1[:n], h2[:n], h3[:n]
	w0, w1, w2, w3 = w0[:n], w1[:n], w2[:n], w3[:n]
	var i0, q0, i1, q1, i2, q2, i3, q3 float32
	for j := n - 1; j >= 0; j-- {
		c, s := h0[j], w0[j]
		i0 += c * real(s)
		q0 += c * imag(s)
		c, s = h1[j], w1[j]
		i1 += c * real(s)
		q1 += c * imag(s)
		c, s = h2[j], w2[j]
		i2 += c * real(s)
		q2 += c * imag(s)
		c, s = h3[j], w3[j]
		i3 += c * real(s)
		q3 += c * imag(s)
	}
	return complex(i0, q0), complex(i1, q1), complex(i2, q2), complex(i3, q3)
}

// Reset clears the sample history and the commutator / decimator
// state so the next Process call starts a fresh stream — leaving the
// prototype filter branches intact.
func (r *Resampler) Reset() {
	for i := range r.work {
		r.work[i] = 0
	}
	r.idx = 0
	r.mCount = 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
