package listen

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
)

// ratePlan is how a receiver gets from the SDR rate to the audio rate: an
// integer decimation to the channel rate, then a rational resampling l/m to
// the audio rate.
type ratePlan struct {
	decim     int
	chanRate  float64
	l, m      int
	audioRate float64
}

const (
	// chanRateSlack is how far above a mode's lowest channel rate the plan
	// may go to find a decimation that leaves a simple audio ratio.
	chanRateSlack = 1.5
	// maxResampleTerm bounds both terms of the audio resampling ratio. The
	// resampler holds one filter branch per unit of l and steps through
	// them for every input sample.
	maxResampleTerm = 256
)

// planRates picks the decimation and the audio ratio for a stream at inHz,
// a mode whose channel rate is at least chanHz, and an audio rate of
// audioHz.
//
// Any decimation that leaves the channel rate between chanHz and
// chanRateSlack times it will do for the filters, so the choice is made for
// the audio: the decimation whose channel rate reaches audioHz exactly by
// the simplest ratio. For a whole-number SDR rate audioHz/chanRate is a
// ratio of whole numbers, and dsp.NearRatio returns it exactly when its
// terms fit; 2.4 MS/s narrow FM is 50:1 to 48 kHz and then 1/3, 2.048 MS/s
// is 32:1 to 64 kHz and then 1/4. When no decimation gives an exact ratio
// (an SDR rate that is not a whole number, or one with a large prime factor)
// the nearest ratio is used and audioRate is what it really produces.
func planRates(inHz, chanHz, audioHz float64) ratePlan {
	hi := int(inHz / chanHz)
	if hi < 1 {
		hi = 1
	}
	lo := int(math.Ceil(inHz / (chanHz * chanRateSlack)))
	if lo < 1 {
		lo = 1
	}
	if lo > hi {
		lo = hi
	}
	var best ratePlan
	bestErr := math.Inf(1)
	// From the largest decimation down, replacing only on a strictly better
	// ratio: among equals the lowest channel rate, the cheapest to filter,
	// wins.
	for d := hi; d >= lo; d-- {
		chanRate := inHz / float64(d)
		want := audioHz / chanRate
		l, m := dsp.NearRatio(want, maxResampleTerm)
		got := float64(l) / float64(m)
		err := math.Abs(got-want) / want
		if err < 1e-12 {
			err = 0
		}
		if err < bestErr || (err == bestErr && l < best.l) {
			best = ratePlan{decim: d, chanRate: chanRate, l: l, m: m, audioRate: chanRate * got}
			bestErr = err
		}
	}
	if bestErr == 0 {
		// Exact: say so exactly, without the rounding of the divisions.
		best.audioRate = audioHz
	}
	return best
}
