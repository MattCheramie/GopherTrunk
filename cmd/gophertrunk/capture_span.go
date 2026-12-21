package main

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/siglab"
)

// What the whole captured span held while a slice was recorded (#1261).
//
// `capture -center … -bandwidth …` keeps a narrow slice of what the SDR
// delivers, and the file can say nothing about the rest. The #1261 reporter
// recorded a 48 kHz slice at 448.900 MHz while keying a System Fusion radio:
// the whole slice rose 19 dB, flat, with no carrier in it, so the
// transmission was somewhere else in the span (or splatter from an
// overloaded front end) and the file could not say where. spanProbe watches
// the span the slice was cut from, and the capture command names the
// strongest signal in it when that signal is not inside the slice.

const (
	// spanProbeFFT is the transform length of one look at the span: 146 Hz
	// bins at 2.4 MS/s, 610 Hz at 10 MS/s.
	spanProbeFFT = 1 << 14
	// spanProbeEverySec is how often the span is looked at. A look every
	// 100 ms catches a push-to-talk transmission of any useful length and
	// costs one 16k-point transform per look on the capture goroutine.
	spanProbeEverySec = 0.1
	// spanChannelHz is the width the span's power is summed over: one
	// narrowband channel, so a modulated signal reads as one level.
	spanChannelHz = 12500.0
	// spanDCGuardHz keeps the tuner's own DC line out of the search for a
	// signal outside the slice: an RTL-SDR's spike at the LO is why a slice
	// is offset from the tuned frequency in the first place.
	spanDCGuardHz = 7500.0
	// spanPeakMinDB is how far over the span's floor the strongest signal
	// must stand to be reported at all; spanPeakOverSliceDB is how much
	// stronger than anything in the slice it must be for the capture to
	// warn that the slice missed it.
	spanPeakMinDB       = 15.0
	spanPeakOverSliceDB = 10.0
)

// spanProbe keeps, for each frequency in the span, the largest
// channel-wide power any look saw (a max hold), so a transmission that was
// up for part of the capture still shows.
type spanProbe struct {
	rateHz  float64
	every   int64 // samples between the starts of two looks
	pos     int64 // absolute index of the next sample fed
	next    int64 // absolute index the next look starts at
	buf     []complex64
	plan    *fft.Plan32
	win     []float32
	spec    []complex64
	power   []float64
	hold    []float64
	looks   int
	halfWid int // the channel sum covers bins k-halfWid .. k+halfWid
}

func newSpanProbe(rateHz float64) *spanProbe {
	if rateHz <= 0 {
		return nil
	}
	n := spanProbeFFT
	s := &spanProbe{
		rateHz: rateHz,
		every:  max(int64(rateHz*spanProbeEverySec), int64(n)),
		buf:    make([]complex64, 0, n),
		plan:   fft.New32(n),
		win:    make([]float32, n),
		spec:   make([]complex64, n),
		power:  make([]float64, n),
		hold:   make([]float64, n),
	}
	for i := range s.win {
		s.win[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n)))
	}
	binHz := rateHz / float64(n)
	s.halfWid = int(math.Round(spanChannelHz / binHz / 2))
	return s
}

// feed takes the SDR's stream in order.
func (s *spanProbe) feed(chunk []complex64) {
	if s == nil {
		return
	}
	for len(chunk) > 0 {
		if s.pos < s.next {
			skip := min(s.next-s.pos, int64(len(chunk)))
			s.pos += skip
			chunk = chunk[skip:]
			continue
		}
		take := min(cap(s.buf)-len(s.buf), len(chunk))
		s.buf = append(s.buf, chunk[:take]...)
		s.pos += int64(take)
		chunk = chunk[take:]
		if len(s.buf) == cap(s.buf) {
			s.look()
			s.buf = s.buf[:0]
			s.next += s.every
		}
	}
}

// look folds one window into the max hold.
func (s *spanProbe) look() {
	n := len(s.buf)
	s.plan.ForwardWindowed(s.spec, s.buf, s.win)
	for k, v := range s.spec {
		re, im := float64(real(v)), float64(imag(v))
		s.power[k] = re*re + im*im
	}
	// Circular running sum over one channel width.
	var sum float64
	for j := -s.halfWid; j <= s.halfWid; j++ {
		sum += s.power[(j+n)%n]
	}
	for k := 0; k < n; k++ {
		if k > 0 {
			sum -= s.power[(k-1-s.halfWid+n)%n]
			sum += s.power[(k+s.halfWid)%n]
		}
		if sum > s.hold[k] {
			s.hold[k] = sum
		}
	}
	s.looks++
}

// spanSlice is one slice the capture recorded: its offset from the tuned
// frequency and its width.
type spanSlice struct {
	offsetHz, widthHz float64
}

// spanResult is what the span held. Levels are dB over the span's floor
// (the median channel-wide power).
type spanResult struct {
	OK           bool
	PeakOffsetHz float64 // strongest signal outside the DC guard (or in a slice), from the tuned frequency
	PeakDB       float64
	InSlice      bool    // that signal lies inside a slice
	SliceDB      float64 // strongest signal inside any slice
}

// result compares the span with the slices that were kept.
func (s *spanProbe) result(kept []spanSlice) spanResult {
	if s == nil || s.looks == 0 {
		return spanResult{}
	}
	n := len(s.hold)
	sorted := slices.Clone(s.hold)
	slices.Sort(sorted)
	floor := sorted[n/2]
	if floor <= 0 {
		return spanResult{}
	}
	binHz := s.rateHz / float64(n)
	inSlice := func(f float64) bool {
		for _, k := range kept {
			if math.Abs(f-k.offsetHz) <= k.widthHz/2 {
				return true
			}
		}
		return false
	}
	r := spanResult{OK: true, PeakDB: math.Inf(-1), SliceDB: math.Inf(-1)}
	for k, p := range s.hold {
		f := float64(k) * binHz
		if k >= n/2 {
			f -= s.rateHz
		}
		db := 10 * math.Log10(p/floor)
		in := inSlice(f)
		if in && db > r.SliceDB {
			r.SliceDB = db
		}
		if !in && math.Abs(f) < spanDCGuardHz {
			continue
		}
		if db > r.PeakDB {
			r.PeakDB, r.PeakOffsetHz, r.InSlice = db, f, in
		}
	}
	if math.IsInf(r.SliceDB, -1) {
		r.SliceDB = 0
	}
	if math.IsInf(r.PeakDB, -1) {
		r.OK = false
	}
	return r
}

// missedSlice reports whether the span's strongest signal is a real one the
// slices left out.
func (r spanResult) missedSlice() bool {
	return r.OK && !r.InSlice && r.PeakDB >= spanPeakMinDB && r.PeakDB-r.SliceDB >= spanPeakOverSliceDB
}

// spanReport renders what the capture command prints about the span: an
// information line when the strongest signal stands clear of the floor,
// and a warning when the slices missed it. tunedHz is -freq.
func spanReport(r spanResult, tunedHz uint64, kept []spanSlice) (info, warning string) {
	if !r.OK || r.PeakDB < spanPeakMinDB {
		return "", ""
	}
	peakHz := float64(tunedHz) + r.PeakOffsetHz
	where := "inside the slice"
	if !r.InSlice {
		where = "outside the slice"
	}
	info = fmt.Sprintf("capture: strongest signal in the captured span: %.4f MHz, %.0f dB above the span's noise floor, %s (the slice's strongest is %.0f dB above it)",
		peakHz/1e6, r.PeakDB, where, r.SliceDB)
	if !r.missedSlice() {
		return info, ""
	}
	var parts []string
	for _, k := range kept {
		parts = append(parts, fmt.Sprintf("%.4f MHz ± %.1f kHz", (float64(tunedHz)+k.offsetHz)/1e6, k.widthHz/2e3))
	}
	warning = fmt.Sprintf("capture: WARNING — the strongest signal in the captured span is at %.4f MHz, %.0f dB above the noise floor, and the slice (%s) holds nothing within %.0f dB of it, so the file does not contain it. "+
		"If that is the transmission you meant to record, check the radio's frequency or set -center to it and capture again. "+
		"A transmitter close enough to overload the SDR also spreads energy across the whole span, which raises the slice's level with no carrier in it. issue #1261",
		peakHz/1e6, r.PeakDB, strings.Join(parts, ", "), r.PeakDB-r.SliceDB)
	return info, warning
}

// captureCheckFor is the sidecar's record of what the slice cannot show:
// the SDR's own clip share and the span's strongest signal.
func captureCheckFor(p *carrierProbe, r spanResult, tunedHz uint64) *siglab.CaptureCheck {
	c := &siglab.CaptureCheck{ADCClipPct: math.Round(p.ClipRatio()*1000) / 10}
	if r.OK && r.PeakDB >= spanPeakMinDB {
		c.SpanPeakHz = uint64(math.Round(float64(tunedHz) + r.PeakOffsetHz))
		c.SpanPeakDB = math.Round(r.PeakDB*10) / 10
		c.SlicePeakDB = math.Round(r.SliceDB*10) / 10
		c.SpanPeakInSlice = r.InSlice
	}
	return c
}
