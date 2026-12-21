package espsdr

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/window"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// The survey answers the question the firmware cannot: where does this
// board receive? It accepts every tune from 100 to 6000 MHz and reports no
// PLL lock, so the answer has to come from the samples. At each step the
// board is tuned to f and then to f + shift, and the two spectra are
// compared. Where the radio receives, whatever is on the air (a Wi-Fi
// router, a carrier, the board's own clock harmonics) moves down by exactly
// the shift between the two looks. Where it does not, the spectrum does not
// follow the tune: it stays put (an LO left where it last locked) or changes
// some other way. A band with nothing above the noise in it cannot be
// judged either way.
//
// Limits, all from the method: a step is judged by what dominates its
// spectrum, so a spur the board makes in its own baseband (fixed in the
// samples whatever the tuning) that outweighs everything on the air reads
// as stuck where the board does receive; the peak offset and the two
// agreement figures of each step are reported so the two can be told apart.
// An edge of the reception band is known to within a step plus the shift:
// near the top edge the second look's tune fails first. None of this is
// tested on hardware yet.

// Verdict is what a survey step concluded.
type Verdict int

const (
	// VerdictFollows: the spectrum moved with the tune: the board receives here.
	VerdictFollows Verdict = iota
	// VerdictStuck: the spectrum stayed where it was when the tune moved:
	// the LO did not follow, so the board does not receive here.
	VerdictStuck
	// VerdictQuiet: nothing stood above the noise, so the step cannot be
	// judged. A signal source near the board (a Wi-Fi router, a signal
	// generator) gives it something to see.
	VerdictQuiet
	// VerdictUnclear: there was something on the air, but it moved neither
	// with the tune nor not at all.
	VerdictUnclear
	// VerdictRefused: the firmware refused the tune or the capture.
	VerdictRefused
)

func (v Verdict) String() string {
	switch v {
	case VerdictFollows:
		return "follows"
	case VerdictStuck:
		return "stuck"
	case VerdictQuiet:
		return "quiet"
	case VerdictUnclear:
		return "unclear"
	case VerdictRefused:
		return "refused"
	}
	return "?"
}

// SurveyOptions sets a survey up. Zero values take the defaults.
type SurveyOptions struct {
	// FromMHz / ToMHz bound the steps (default: the firmware's accepted
	// range); StepMHz is the distance between them (default 10).
	FromMHz, ToMHz, StepMHz int
	// ShiftMHz is the second look's offset (default: an eighth of the
	// sample rate, at least 1 MHz).
	ShiftMHz int
	// Bursts per look (default 2), averaged into one spectrum.
	Bursts int
	// Progress, when set, is told each step as it is measured.
	Progress func(SurveyStep)
}

// SurveyStep is one step of a survey.
type SurveyStep struct {
	MHz          int
	Verdict      Verdict
	FloorDBFS    float64 // median bin of the first look
	PeakDB       float64 // strongest bin over the floor, either look, the DC bins left out
	PeakOffsetHz float64 // where that bin is, from the tuned frequency
	BestShiftHz  float64 // the shift the two looks agree best at
	FollowCorr   float64 // how well they agree at the tune's shift (0–1)
	StillCorr    float64 // how well they agree unshifted (0–1)
	ClipPct      float64 // samples at the converter's rail, either look
	Err          string  // why a refused step was refused
}

// Survey constants.
const (
	surveyFFT = 1024
	// surveyQuietDB: a look whose strongest bin is less than this over its
	// median holds nothing to compare.
	surveyQuietDB = 6
	// surveyMinCorr: below this the looks do not agree at any shift.
	surveyMinCorr = 0.5
	// surveyLagSlack is how many bins from the expected shift (or from no
	// shift) the best agreement may land and still count.
	surveyLagSlack = 2
	// surveyDCBins is how many bins either side of the centre are left out:
	// what is left of the DC offset after its removal does not move with
	// the tune.
	surveyDCBins = 2
)

// Survey steps d across opts' range and judges each step (see Verdict). It
// leaves d tuned to its last step. A cancelled ctx ends the survey with the
// steps measured so far and ctx's error.
func Survey(ctx context.Context, d *Device, opts SurveyOptions) ([]SurveyStep, error) {
	if opts.FromMHz == 0 {
		opts.FromMHz = d.board.RangeLoMHz
	}
	if opts.ToMHz == 0 {
		opts.ToMHz = d.board.RangeHiMHz
	}
	if opts.StepMHz <= 0 {
		opts.StepMHz = 10
	}
	if opts.Bursts <= 0 {
		opts.Bursts = 2
	}
	d.mu.Lock()
	rate := d.rate
	d.mu.Unlock()
	if opts.ShiftMHz <= 0 {
		opts.ShiftMHz = max(1, int(rate/8/1_000_000))
	}
	lo, hi := d.board.RangeLoMHz, d.board.RangeHiMHz
	switch {
	case opts.FromMHz > opts.ToMHz:
		return nil, fmt.Errorf("espsdr: survey from %d MHz to %d MHz: the start is above the end", opts.FromMHz, opts.ToMHz)
	case opts.FromMHz < lo || opts.ToMHz > hi:
		return nil, fmt.Errorf("espsdr: survey from %d MHz to %d MHz: the firmware tunes %d–%d MHz", opts.FromMHz, opts.ToMHz, lo, hi)
	case hi-lo < opts.ShiftMHz:
		return nil, fmt.Errorf("espsdr: the firmware tunes %d–%d MHz, less than the survey's %d MHz shift", lo, hi, opts.ShiftMHz)
	}
	if float64(opts.ShiftMHz)*1e6 >= float64(rate)/2 {
		return nil, fmt.Errorf("espsdr: a %d MHz shift leaves nothing in common between two looks at %s", opts.ShiftMHz, formatRate(rate))
	}
	binHz := float64(rate) / surveyFFT
	lag := int(math.Round(float64(opts.ShiftMHz) * 1e6 / binHz))
	plan := fft.New32(surveyFFT)
	win := make([]float32, surveyFFT)
	for i, w := range window.Hann(surveyFFT) {
		win[i] = float32(w)
	}
	var steps []SurveyStep
	for mhz := opts.FromMHz; mhz <= opts.ToMHz; mhz += opts.StepMHz {
		if err := ctx.Err(); err != nil {
			return steps, err
		}
		st := SurveyStep{MHz: mhz}
		looks := [2][]float64{}
		var clip float64
		var err error
		// The second look is Δ above, or Δ below at the top of the range.
		below := mhz+opts.ShiftMHz > hi
		second := mhz + opts.ShiftMHz
		if below {
			second = mhz - opts.ShiftMHz
		}
		for i, f := range []int{mhz, second} {
			var c float64
			looks[i], c, err = surveyLook(ctx, d, plan, win, uint64(f)*1_000_000, opts.Bursts)
			if err != nil {
				break
			}
			clip = max(clip, c)
		}
		if err != nil {
			var re *ReplyError
			if ctx.Err() != nil || errors.Is(err, serialport.ErrGone) || !errors.As(err, &re) {
				return steps, err
			}
			st.Verdict, st.Err = VerdictRefused, err.Error()
		} else {
			st.FloorDBFS = median(looks[0])
			if below {
				// The look below is the lower one: the spectrum moves up.
				looks[0], looks[1] = looks[1], looks[0]
			}
			j := JudgeShift(looks[0], looks[1], lag)
			st.Verdict, st.PeakDB = j.Verdict, j.PeakDB
			st.PeakOffsetHz = float64(j.PeakBin-surveyFFT/2) * binHz
			st.BestShiftHz = float64(j.BestLag) * binHz
			st.FollowCorr, st.StillCorr = j.FollowCorr, j.StillCorr
			st.ClipPct = 100 * clip
		}
		steps = append(steps, st)
		if opts.Progress != nil {
			opts.Progress(st)
		}
	}
	return steps, nil
}

// surveyLook tunes d to hz and returns the average power spectrum of n
// bursts, in dB full scale with DC at index surveyFFT/2, and the largest
// share of samples at the converter's rail.
func surveyLook(ctx context.Context, d *Device, plan *fft.Plan32, win []float32, hz uint64, n int) ([]float64, float64, error) {
	if err := d.SetCenterFreqHz(hz); err != nil {
		return nil, 0, err
	}
	var wsum float64
	for _, w := range win {
		wsum += float64(w) * float64(w)
	}
	acc := make([]float64, surveyFFT)
	out := make([]complex64, surveyFFT)
	frames := 0
	var clip float64
	for range n {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		iq, _, err := d.burst()
		if err != nil {
			return nil, 0, err
		}
		clip = max(clip, d.LastClipFraction())
		for off := 0; off+surveyFFT <= len(iq); off += surveyFFT {
			plan.ForwardWindowed(out, iq[off:off+surveyFFT], win)
			for k, x := range out {
				acc[(k+surveyFFT/2)%surveyFFT] += float64(real(x))*float64(real(x)) + float64(imag(x))*float64(imag(x))
			}
			frames++
		}
	}
	if frames == 0 {
		return nil, 0, fmt.Errorf("espsdr: a burst of %d samples is shorter than the survey's %d-point FFT", d.samples, surveyFFT)
	}
	db := make([]float64, surveyFFT)
	for k, p := range acc {
		// Power per bin of a full-scale complex tone's total is 0 dBFS
		// summed over the bins; the floor is then dBFS per bin.
		db[k] = 10 * math.Log10(p/float64(frames)/(surveyFFT*wsum)+1e-20)
	}
	return db, clip, nil
}

// ShiftJudgement is what JudgeShift found.
type ShiftJudgement struct {
	Verdict               Verdict
	FloorDB, PeakDB       float64
	PeakBin               int
	BestLag               int
	FollowCorr, StillCorr float64
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/2]
}

// JudgeShift compares two power spectra in dB (DC at the middle index),
// the second taken with the tuning lag bins higher. Where the radio follows
// the tune, a signal at bin k+lag of a sits at bin k of b. Each spectrum is
// taken over its median and below-floor bins set to zero, so only what
// stands above the noise is compared; the bins around DC are left out.
func JudgeShift(a, b []float64, lag int) ShiftJudgement {
	n := len(a)
	ea, floorA := aboveFloor(a)
	eb, _ := aboveFloor(b)
	j := ShiftJudgement{FloorDB: floorA}
	for k := range n {
		for _, e := range []float64{ea[k], eb[k]} {
			if e > j.PeakDB {
				j.PeakDB, j.PeakBin = e, k
			}
		}
	}
	if j.PeakDB < surveyQuietDB {
		j.Verdict = VerdictQuiet
		return j
	}
	best, bestLag := -1.0, 0
	for l := -2 * lag; l <= 2*lag; l++ {
		c := shiftCorr(ea, eb, l)
		if c > best {
			best, bestLag = c, l
		}
	}
	j.BestLag = bestLag
	j.FollowCorr, j.StillCorr = shiftCorr(ea, eb, lag), shiftCorr(ea, eb, 0)
	switch {
	case best < surveyMinCorr:
		j.Verdict = VerdictUnclear
	case abs(bestLag-lag) <= surveyLagSlack:
		j.Verdict = VerdictFollows
	case abs(bestLag) <= surveyLagSlack:
		j.Verdict = VerdictStuck
	default:
		j.Verdict = VerdictUnclear
	}
	return j
}

// aboveFloor returns how far each bin stands over the spectrum's median (0
// at or below it, and in the DC bins) and the median.
func aboveFloor(db []float64) ([]float64, float64) {
	med := median(db)
	out := make([]float64, len(db))
	mid := len(db) / 2
	for k, v := range db {
		if k >= mid-surveyDCBins && k <= mid+surveyDCBins {
			continue
		}
		out[k] = max(0, v-med)
	}
	return out, med
}

// shiftCorr is the normalized agreement of a[k+l] and b[k] over the bins
// both cover.
func shiftCorr(a, b []float64, l int) float64 {
	var ab, aa, bb float64
	for k := range b {
		i := k + l
		if i < 0 || i >= len(a) {
			continue
		}
		ab += a[i] * b[k]
		aa += a[i] * a[i]
		bb += b[k] * b[k]
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// SurveyRun is a run of consecutive steps with one verdict.
type SurveyRun struct {
	Verdict        Verdict
	FromMHz, ToMHz int
}

// SurveyRuns groups steps into runs of one verdict.
func SurveyRuns(steps []SurveyStep) []SurveyRun {
	var runs []SurveyRun
	for _, s := range steps {
		if n := len(runs); n > 0 && runs[n-1].Verdict == s.Verdict {
			runs[n-1].ToMHz = s.MHz
			continue
		}
		runs = append(runs, SurveyRun{Verdict: s.Verdict, FromMHz: s.MHz, ToMHz: s.MHz})
	}
	return runs
}

// SurveySummary describes a survey for the terminal: where the spectrum
// followed the tune, beside the chip's measured reception.
func SurveySummary(chip, family string, steps []SurveyStep, stepMHz int) string {
	var b strings.Builder
	var follows []string
	for _, r := range SurveyRuns(steps) {
		if r.Verdict == VerdictFollows {
			follows = append(follows, fmt.Sprintf("%d–%d", r.FromMHz, r.ToMHz))
		}
	}
	if len(follows) == 0 {
		b.WriteString("survey: the spectrum followed the tune at no step")
	} else {
		fmt.Fprintf(&b, "survey: the spectrum followed the tune at %s MHz", strings.Join(follows, ", "))
	}
	fmt.Fprintf(&b, " (each edge to within a %d MHz step; the step at a top edge reads stuck, its second look being past the edge)\n", stepMHz)
	if bands := ExpectedReception(family); bands != nil {
		fmt.Fprintf(&b, "survey: upstream measured the %s receiving at %s (one board, October 2026)\n", chip, FormatBands(bands))
	}
	count := map[Verdict]int{}
	for _, s := range steps {
		count[s.Verdict]++
	}
	fmt.Fprintf(&b, "survey: %d steps: %d follows, %d stuck, %d quiet, %d unclear, %d refused\n",
		len(steps), count[VerdictFollows], count[VerdictStuck], count[VerdictQuiet], count[VerdictUnclear], count[VerdictRefused])
	if count[VerdictQuiet] > 0 {
		b.WriteString("survey: a quiet step held nothing above the noise to compare, so it says nothing either way; a signal source near the board (a Wi-Fi router, a signal generator) lets it be judged\n")
	}
	return b.String()
}
