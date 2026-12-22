package espsdr

import "github.com/MattCheramie/GopherTrunk/internal/dsp/filter"

// halfband decimates by two with a half-band FIR: every tap at an even
// distance from the centre but the centre itself is zero, so an output
// costs about a quarter of the filter's length in multiplies. It carries
// the 40 MS/s stream to 20 MS/s (the general polyphase filter took twice
// the real-time budget there on a 2.1 GHz server core), and a cascade of
// them 16 MS/s to 8, 4 or 2: each stage keeps its folds out of the inner
// 80 % of its own output, which the next stage's passband is inside.
type halfband struct {
	h      [halfbandPairs]float32 // taps at ±1, ±3, ±5, … from the centre
	centre float32
	buf    []complex64
	next   int // index in buf of the next output's centre
}

// The half-band filter: 39 taps, Kaiser β 6 (about 60 dB of stopband).
// Flat to 0.2 of the input rate (80 % of the output's band), stopband from
// 0.3, so nothing folds into the inner 80 % of the delivered band.
const (
	halfbandTaps  = 39
	halfbandBeta  = 6.0
	halfbandPairs = (halfbandTaps + 1) / 4 // nonzero taps on one side
	halfbandReach = 2*halfbandPairs - 1    // samples either side of an output's centre
)

func newHalfband() *halfband {
	proto := filter.LowpassKaiser(halfbandTaps, 0.25, halfbandBeta)
	mid := (len(proto) - 1) / 2
	f := &halfband{centre: proto[mid]}
	for j := range f.h {
		f.h[j] = proto[mid+1+2*j]
	}
	// Start from silence, so the first input is the first output's centre.
	f.buf = make([]complex64, halfbandReach, 4096)
	f.next = halfbandReach
	return f
}

// process appends to dst every second sample of src, filtered.
func (f *halfband) process(dst, src []complex64) []complex64 {
	f.buf = append(f.buf, src...)
	buf, h, mid := f.buf, &f.h, f.centre
	c := f.next
	for ; c+halfbandReach < len(buf); c += 2 {
		// Fixed-size windows let the compiler drop the bounds checks.
		lo := (*[halfbandReach]complex64)(buf[c-halfbandReach : c])
		hi := (*[halfbandReach]complex64)(buf[c+1 : c+1+halfbandReach])
		var re, im float32
		for j := 0; j < halfbandPairs; j++ {
			a, b := lo[halfbandReach-1-2*j], hi[2*j]
			re += h[j] * (real(a) + real(b))
			im += h[j] * (imag(a) + imag(b))
		}
		x := buf[c]
		dst = append(dst, complex(re+mid*real(x), im+mid*imag(x)))
	}
	// Keep what the next outputs still reach back to.
	keep := c - halfbandReach
	n := copy(f.buf, f.buf[keep:])
	f.buf = f.buf[:n]
	f.next = c - keep
	return dst
}
