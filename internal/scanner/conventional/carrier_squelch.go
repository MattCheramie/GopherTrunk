package conventional

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// CarrierSquelch is the scan list's FM noise squelch (fm_noise_squelch.go) as
// a stand-alone gate, for an FM voice chain with no scanner in front of it: a
// trunked analog voice channel (issue #1408). The control channel says when
// such a call starts, but nothing on it says when the transmitter unkeys, so
// without a squelch the chain demodulates the empty channel at full scale
// until the call is ended some other way.
//
// It runs the scan list's own chain on the voice chain's IQ (decimate to
// ~48 kHz, the ±toneChannelCutoffHz channel filter, fmNoiseMeter) with the
// same thresholds, so it opens and closes on the same evidence: a carrier
// quiets the discriminator, receiver noise never does, at any gain.
//
// One stage is added, because a trunked voice SDR is usually tuned ONTO its
// channel where the scan list tunes beside it: the tuner's DC line then sits
// in the channel. It is a constant, i.e. an unmodulated "carrier" exactly on
// the tuned frequency, and it quiets the discriminator like one. On the
// reporter's captures it stood at -58.5 dBFS beside -56.8 dBFS of noise in
// the channel, and the meter read 0.67 to 0.75 on the empty channel where
// noise alone reads 1. A line stronger than the noise holds the meter open
// for good (TestCarrierSquelchWithStrongDCLine fails that way with the
// tracker switched off). A lower RF gain gives that on a tuner whose line
// does not fall with its noise; that was not measured on the reporter's
// hardware.
//
// A one-pole DC tracker takes the line out ahead of the channel filter. It
// removes only what stands still within ±carrierSquelchDCHz of the tuned
// frequency: a real carrier is never that close for long, and one that is
// modulated is not a line at all.
type CarrierSquelch struct {
	pre        *dsp.Resampler // nil when the input is already near toneRefRateHz
	chanFilter *filter.FIR    // nil when the rate is too low to need one
	scratch    []complex64
	chanBuf    []complex64
	noise      *fmNoiseMeter

	dcRe, dcIm float64
	dcAlpha    float64
	// settle is how many decimated samples the DC tracker still runs
	// before the meter is fed. Until it has found the tuner's line, that
	// line would read as a carrier on an empty channel.
	settle int

	open  bool
	level float64
}

// carrierSquelchDCHz is the corner of the DC tracker: wide enough that it
// forgets a carrier that has just dropped within a few tens of milliseconds
// (its estimate rings at the carrier's own offset until then, and that ring
// would itself read as a carrier), narrow enough that a real carrier would
// have to sit within a fraction of it, unmodulated, to be weakened.
const carrierSquelchDCHz = 20.0

// carrierSquelchSettleTaus is how many time constants the DC tracker runs
// before the first measurement: its estimate is then within 1 % (-43 dB) of
// the line.
const carrierSquelchSettleTaus = 5.0

// NewCarrierSquelch builds the squelch for an IQ stream at sampleHz, or nil
// when the rate leaves no room for the measurement (the chain then runs
// ungated, as it did before).
func NewCarrierSquelch(sampleHz float64) *CarrierSquelch {
	if sampleHz <= 0 {
		return nil
	}
	rate, m := channelRateFor(sampleHz)
	noise := newFMNoiseMeter(rate)
	if noise == nil {
		return nil
	}
	var pre *dsp.Resampler
	if m > 1 {
		pre = dsp.NewResampler(1, m, m*8+1, 8.6)
	}
	return &CarrierSquelch{
		pre:        pre,
		chanFilter: channelFilterFor(rate),
		noise:      noise,
		dcAlpha:    1 - math.Exp(-2*math.Pi*carrierSquelchDCHz/rate),
		settle:     int(carrierSquelchSettleTaus * rate / (2 * math.Pi * carrierSquelchDCHz)),
		level:      PowerDbFS(nil),
	}
}

// Process folds one IQ chunk into the squelch and reports its state after
// it. ok is false until the first measurement window is complete (about
// 65 ms into the stream: the DC tracker's settling, then one window); the
// chain should treat that as closed, since nothing has shown a carrier yet.
// After that the squelch reports a carrier about 25 ms after it appears and
// its loss 20 to 40 ms after it drops (the window, plus the few milliseconds
// the DC tracker takes to forget a carrier near the tuned frequency).
func (s *CarrierSquelch) Process(iq []complex64) (open, ok bool) {
	if s.pre != nil {
		s.scratch = s.pre.Process(s.scratch[:0], iq)
	} else {
		s.scratch = append(s.scratch[:0], iq...)
	}
	x := s.scratch
	re, im, a := s.dcRe, s.dcIm, s.dcAlpha
	for i, v := range x {
		re += a * (float64(real(v)) - re)
		im += a * (float64(imag(v)) - im)
		x[i] = complex(real(v)-float32(re), imag(v)-float32(im))
	}
	s.dcRe, s.dcIm = re, im
	if s.chanFilter != nil {
		s.chanBuf = s.chanFilter.Process(s.chanBuf[:0], x)
		x = s.chanBuf
	}
	if s.settle > 0 {
		// The filters still see these samples, so their histories are
		// full when the meter starts.
		n := min(s.settle, len(x))
		s.settle -= n
		x = x[n:]
	}
	if len(x) > 0 {
		s.noise.feed(x)
		s.level = PowerDbFS(x)
	}
	r := s.noise.ratio()
	if math.IsInf(r, 1) {
		return false, false
	}
	if s.open {
		if r >= fmNoiseHoldRatio {
			s.open = false
		}
	} else if r < fmNoiseOpenRatio {
		s.open = true
	}
	return s.open, true
}

// QuietingDb is the latest reading as the quieting an FM receiver's squelch
// shows: 0 dB on noise, rising with the carrier. ok is false before the first
// window.
func (s *CarrierSquelch) QuietingDb() (db float64, ok bool) {
	return s.noise.quietingDb()
}

// LevelDbFS is the in-channel power of the last chunk, tuner DC removed.
func (s *CarrierSquelch) LevelDbFS() float64 { return s.level }
