package espsdr

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/cmplx"
	"slices"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
)

// PPMOptions says how MeasurePPM measures.
type PPMOptions struct {
	// CarrierHz is the reference carrier's frequency.
	CarrierHz uint64
	// GainTenth is the gain: -1 for the chip's AGC, else a manual index
	// ×10. A strong unmodulated carrier drives the converter to its rail
	// under the AGC, so a manual index is the better choice.
	GainTenth int
	// For is how long to measure; 0 is 4 s.
	For time.Duration
	// Bursts uses bursts even on a board that streams.
	Bursts bool
	// MaxPPM is how far from the configured correction the carrier is
	// looked for; 0 is 30 ppm. A stream at 250 kS/s holds about ±68 kHz
	// beside its centre, which at 2.4 GHz is about ±28 ppm.
	MaxPPM float64
}

// PPMResult is what MeasurePPM found.
type PPMResult struct {
	CarrierHz uint64
	// Configured is the correction the device had, and PPM the board's
	// error: Configured plus what the carrier's position showed.
	Configured, PPM float64
	// Uncertainty is one standard error of PPM, from the spread of the
	// individual estimates (it does not include the reference's own
	// error).
	Uncertainty float64
	// Stream is true for a stream measurement, false for bursts.
	Stream bool
	RateHz uint32
	// TunedHz is where the board was tuned, and ExpectedHz and MeasuredHz
	// where the carrier should have been and was, relative to it.
	TunedHz                uint64
	ExpectedHz, MeasuredHz float64
	// SNRdB is the carrier over the median of its search window.
	SNRdB float64
	// Estimates is how many pieces of IQ were measured (10 ms blocks of
	// the stream, or bursts).
	Estimates int
	// StreamStats are the stream's counters (stream only).
	StreamStats StreamStats
}

const (
	ppmDefaultFor    = 4 * time.Second
	ppmDefaultMax    = 30.0
	ppmStreamRate    = 250_000
	ppmBurstOffsetHz = 1_000_000
	// ppmStreamSkip is the stream's start discarded before measuring.
	ppmStreamSkip = 100 * time.Millisecond
	// ppmStreamFFT is the stream's coarse FFT (3.8 Hz bins at 250 kS/s)
	// and ppmStreamBlock its fine blocks (10 ms).
	ppmStreamFFT   = 65536
	ppmStreamBlock = 2500
	// ppmBurstBlocks is how many blocks a burst is cut into for its fine
	// estimate.
	ppmBurstBlocks = 8
	// ppmMinSNR is the weakest carrier MeasurePPM accepts.
	ppmMinSNR = 15.0
)

// MeasurePPM finds a board's crystal error from a carrier of known
// frequency: a signal generator, or another radio whose own clock has been
// corrected. The firmware has no correction of its own and the chips'
// crystals are specified to ±10 ppm, which at 2.4 GHz is ±24 kHz: enough to
// put a narrowband channel off its filter. Not tested on hardware yet.
//
// The board is tuned beside the carrier, not onto it, so the carrier lands
// away from what the board puts at its own centre (the DC of a burst, the
// PLL spur hump of a stream), and its frequency is measured there. On an
// ESP32-S3 over native USB the continuous stream is used, at 250 kS/s with
// the carrier rate/8 above the centre; every other board, or Bursts, takes
// bursts at its default rate with the carrier 1 MHz above the centre.
//
// The board is measured through the correction it was opened with
// (Spec.PPM), and PPM is its whole error, so a measurement with the result
// configured finds the carrier where it should be. It leaves the device tuned beside the carrier, at the rate it used.
func MeasurePPM(ctx context.Context, d *Device, o PPMOptions) (*PPMResult, error) {
	if o.CarrierHz == 0 {
		return nil, errors.New("espsdr: measuring the crystal needs the reference carrier's frequency")
	}
	if o.For <= 0 {
		o.For = ppmDefaultFor
	}
	if o.MaxPPM <= 0 {
		o.MaxPPM = ppmDefaultMax
	}
	d.mu.Lock()
	configured := d.ppm
	d.mu.Unlock()
	r := &PPMResult{CarrierHz: o.CarrierHz, Configured: configured}
	if d.CanStream() && !o.Bursts {
		r.Stream, r.RateHz = true, ppmStreamRate
	} else {
		rate, err := d.burstRate()
		if err != nil {
			return nil, err
		}
		r.RateHz = rate
	}
	if err := d.SetSampleRate(r.RateHz); err != nil {
		return nil, err
	}
	if err := d.SetGain(o.GainTenth); err != nil {
		return nil, err
	}
	offset := float64(ppmBurstOffsetHz)
	if r.Stream {
		offset = float64(r.RateHz) / 8
	}
	if float64(o.CarrierHz) <= offset {
		return nil, fmt.Errorf("espsdr: %d Hz is too low a carrier", o.CarrierHz)
	}
	r.TunedHz = o.CarrierHz - uint64(offset)
	r.ExpectedHz = offset
	if err := d.SetCenterFreqHz(r.TunedHz); err != nil {
		return nil, err
	}
	// The carrier is looked for MaxPPM either side of where it should be,
	// within what the band holds.
	half := o.MaxPPM * 1e-6 * float64(r.TunedHz)
	half = min(half, 0.4*float64(r.RateHz)-offset)
	if half <= 0 {
		return nil, fmt.Errorf("espsdr: at %s nothing beside the centre is left to search", formatRate(r.RateHz))
	}
	lo, hi := offset-half, offset+half
	var err error
	if r.Stream {
		err = measureStreamTone(ctx, d, o.For, lo, hi, r)
	} else {
		err = measureBurstTones(ctx, d, o.For, lo, hi, r)
	}
	if err != nil {
		return r, err
	}
	if r.SNRdB < ppmMinSNR {
		return r, fmt.Errorf("espsdr: the strongest signal within ±%.0f kHz of where the carrier should be is %.1f dB over the noise, under the %.0f dB a measurement needs: "+
			"check the carrier's frequency and level, and the gain", half/1e3, r.SNRdB, ppmMinSNR)
	}
	// The board's centre is the tuning × (1 + error) / (1 + configured):
	// a carrier found low means the board tuned high.
	delta := (r.ExpectedHz - r.MeasuredHz) / float64(r.TunedHz) * 1e6
	r.PPM = configured + delta
	r.Uncertainty /= float64(r.TunedHz) / 1e6
	return r, nil
}

// burstRate is the board's default burst rate: the lowest of 16 MS/s or
// more.
func (d *Device) burstRate() (uint32, error) {
	rates := d.board.Limits.Rates
	if len(rates) == 0 {
		return 0, errors.New("espsdr: the board lists no burst rates")
	}
	best := uint32(0)
	for _, r := range rates {
		if r >= 16_000_000 && (best == 0 || r < best) {
			best = r
		}
	}
	if best == 0 {
		best = slices.Max(rates)
	}
	return best, nil
}

// measureStreamTone runs the stream for dur and measures the carrier
// between lo and hi Hz: a coarse peak from the averaged spectrum, then the
// phase advance between consecutive 10 ms blocks mixed down by it.
func measureStreamTone(ctx context.Context, d *Device, dur time.Duration, lo, hi float64, r *PPMResult) error {
	rate := float64(r.RateHz)
	sctx, cancel := context.WithTimeout(ctx, dur+ppmStreamSkip)
	defer cancel()
	ch, err := d.StreamIQ(sctx)
	if err != nil {
		return err
	}
	skip := int(ppmStreamSkip.Seconds() * rate)
	var iq []complex64
	for chunk := range ch {
		if skip > 0 {
			n := min(skip, len(chunk))
			chunk, skip = chunk[n:], skip-n
		}
		iq = append(iq, chunk...)
	}
	r.StreamStats = d.StreamStats()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(iq) < ppmStreamFFT {
		if err := d.StreamErr(); err != nil {
			return err
		}
		return fmt.Errorf("espsdr: the stream delivered %d samples, too few to measure", len(iq))
	}
	coarse, snr := coarseTone(iq, rate, ppmStreamFFT, lo, hi)
	r.SNRdB = snr
	// Block sums of the signal mixed down by the coarse estimate; a block
	// pair's phase advance is the residual, unambiguous to ±50 Hz.
	var sums []complex128
	step := cmplx.Rect(1, -2*math.Pi*coarse/rate)
	ph := complex(1, 0)
	for i := 0; i+ppmStreamBlock <= len(iq); i += ppmStreamBlock {
		var s complex128
		for _, v := range iq[i : i+ppmStreamBlock] {
			s += complex128(v) * ph
			ph *= step
		}
		ph /= complex(cmplx.Abs(ph), 0)
		sums = append(sums, s)
	}
	resid, spread := phaseSteps(sums, rate/ppmStreamBlock)
	r.MeasuredHz, r.Uncertainty, r.Estimates = coarse+resid, spread, len(sums)
	return nil
}

// measureBurstTones takes bursts for dur and measures the carrier in each:
// a coarse peak from the burst's spectrum, then the phase advance between
// blocks of it. The result is the median.
func measureBurstTones(ctx context.Context, d *Device, dur time.Duration, lo, hi float64, r *PPMResult) error {
	rate := float64(r.RateHz)
	sctx, cancel := context.WithTimeout(ctx, dur)
	defer cancel()
	ch, err := d.StreamIQ(sctx)
	if err != nil {
		return err
	}
	var hz, snrs []float64
	for burst := range ch {
		n := 1
		for n < len(burst) {
			n <<= 1
		}
		coarse, snr := coarseTone(burst, rate, 4*n, lo, hi)
		block := len(burst) / ppmBurstBlocks
		if block == 0 {
			continue
		}
		step := cmplx.Rect(1, -2*math.Pi*coarse/rate)
		ph := complex(1, 0)
		sums := make([]complex128, 0, ppmBurstBlocks)
		for b := 0; b < ppmBurstBlocks; b++ {
			var s complex128
			for _, v := range burst[b*block : (b+1)*block] {
				s += complex128(v) * ph
				ph *= step
			}
			sums = append(sums, s)
		}
		resid, _ := phaseSteps(sums, rate/float64(block))
		hz = append(hz, coarse+resid)
		snrs = append(snrs, snr)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(hz) == 0 {
		if err := d.StreamErr(); err != nil {
			return err
		}
		return errors.New("espsdr: no burst arrived to measure")
	}
	m := median(hz)
	r.MeasuredHz, r.SNRdB, r.Estimates = m, median(snrs), len(hz)
	r.Uncertainty = robustStdErr(hz, m)
	return nil
}

// coarseTone finds the strongest bin between lo and hi Hz of iq's spectrum,
// averaged over n-point Hann-windowed frames (one zero-padded frame when iq
// is shorter), interpolated between bins. snr is the peak over the median
// of the window, in dB.
func coarseTone(iq []complex64, rate float64, n int, lo, hi float64) (hz, snrDB float64) {
	plan := fft.New32(n)
	win := make([]float32, min(n, len(iq)))
	for i := range win {
		win[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(len(win))))
	}
	pow := make([]float64, n)
	in := make([]complex64, n)
	out := make([]complex64, n)
	for start := 0; start == 0 || start+n <= len(iq); start += n {
		clear(in)
		for i, w := range win {
			in[i] = iq[start+i] * complex(w, 0)
		}
		plan.Forward(out, in)
		for i, v := range out {
			pow[i] += float64(real(v))*float64(real(v)) + float64(imag(v))*float64(imag(v))
		}
		if len(iq) < n {
			break
		}
	}
	binHz := rate / float64(n)
	bin := func(f float64) int { return int(math.Round(f / binHz)) }
	at := func(k int) float64 { return pow[((k%n)+n)%n] }
	a, b := bin(lo), bin(hi)
	peak, window := a, make([]float64, 0, b-a+1)
	for k := a; k <= b; k++ {
		window = append(window, at(k))
		if at(k) > at(peak) {
			peak = k
		}
	}
	// Parabolic interpolation on the log power of the peak and its
	// neighbours.
	l, c, rr := math.Log(at(peak-1)+1e-30), math.Log(at(peak)+1e-30), math.Log(at(peak+1)+1e-30)
	frac := 0.0
	if den := l - 2*c + rr; den < 0 {
		frac = 0.5 * (l - rr) / den
	}
	return (float64(peak) + frac) * binHz, 10 * math.Log10(at(peak)/(median(window)+1e-30))
}

// phaseSteps is the frequency, in Hz, of the phase advance between
// consecutive sums taken blockRate times a second: the median of the steps,
// so a gap in the IQ spoils one step only, and its standard error.
func phaseSteps(sums []complex128, blockRate float64) (hz, stdErr float64) {
	if len(sums) < 2 {
		return 0, 0
	}
	steps := make([]float64, 0, len(sums)-1)
	for i := 1; i < len(sums); i++ {
		steps = append(steps, cmplx.Phase(sums[i]*cmplx.Conj(sums[i-1]))/(2*math.Pi)*blockRate)
	}
	m := median(steps)
	return m, robustStdErr(steps, m)
}

// robustStdErr is the standard error of v's median about m, from the
// median absolute deviation.
func robustStdErr(v []float64, m float64) float64 {
	if len(v) < 2 {
		return 0
	}
	dev := make([]float64, len(v))
	for i, x := range v {
		dev[i] = math.Abs(x - m)
	}
	return 1.4826 * median(dev) * math.Sqrt(math.Pi/2) / math.Sqrt(float64(len(v)))
}
