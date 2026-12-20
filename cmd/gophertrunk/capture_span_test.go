package main

import (
	"context"
	"io"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/scanner/ccdecoder"
	"github.com/MattCheramie/GopherTrunk/internal/siglab"
)

// spanTestStream builds rate-Hz IQ: receiver noise at noiseAmp, an FM
// carrier carrying 4800 Bd random 4-level data at offsetHz (amplitude
// carrierAmp, keyed from onSec to offSec), and a DC offset (the RTL-SDR
// LO line).
func spanTestStream(rng *rand.Rand, rate, seconds, offsetHz, carrierAmp, onSec, offSec, noiseAmp, dc float64) []complex64 {
	n := int(rate * seconds)
	iq := make([]complex64, n)
	sps := rate / 4800
	levels := []float64{-1800, -600, 600, 1800}
	var phase float64
	dev := levels[rng.Intn(4)]
	for i := range iq {
		if i%int(sps) == 0 {
			dev = levels[rng.Intn(4)]
		}
		s := complex(noiseAmp*rng.NormFloat64(), noiseAmp*rng.NormFloat64()) + complex(dc, 0)
		t := float64(i) / rate
		phase += 2 * math.Pi * (offsetHz + dev) / rate
		if t >= onSec && t < offSec {
			s += complex(carrierAmp*math.Cos(phase), carrierAmp*math.Sin(phase))
		}
		iq[i] = complex64(s)
	}
	return iq
}

func chunksOf(iq []complex64, size int) <-chan []complex64 {
	src := make(chan []complex64, len(iq)/size+1)
	for i := 0; i < len(iq); i += size {
		src <- iq[i:min(i+size, len(iq))]
	}
	close(src)
	return src
}

// TestCaptureSliceCountsClippingOnTheSDRStream is the #1261 capture defect:
// `capture -center … -bandwidth …` counted ADC-rail samples on the slice it
// recorded, and a slice is filtered and decimated, so its samples never sit
// at the rail however hard the front end clipped. A transmitter overloading
// the SDR outside the slice therefore produced no overload warning at all.
func TestCaptureSliceCountsClippingOnTheSDRStream(t *testing.T) {
	const rate = 240_000.0
	rng := rand.New(rand.NewSource(1261))
	// A transmitter 60 kHz below the tuned frequency, hard into the rail
	// for half a second of a one-second capture.
	iq := spanTestStream(rng, rate, 1.0, -60_000, 3.0, 0.25, 0.75, 0.002, 0)
	for i, s := range iq {
		re := math.Max(-1, math.Min(1, float64(real(s))))
		im := math.Max(-1, math.Min(1, float64(imag(s))))
		iq[i] = complex(float32(re), float32(im))
	}
	ddc := ccdecoder.NewDownconverterWithOffset(rate, 24_000, 50_000)
	_, probe, err := captureStreamSink(context.Background(), func([]complex64) error { return nil }, chunksOf(iq, 4096), uint32(rate), 1.0, ddc)
	if err != nil {
		t.Fatal(err)
	}
	if got := probe.ClipRatio(); got < 0.4 {
		t.Fatalf("ClipRatio = %.3f on a stream half of which sits at the rail; the slice hid the overload", got)
	}
	if w := formatClipWarning(probe.ClipRatio(), 200); !strings.Contains(w, "WARNING") {
		t.Fatalf("no overload warning: %q", w)
	}
}

// TestCaptureSpanNamesASignalOutsideTheSlice: the #1261 file was a 48 kHz
// slice at 448.900 MHz that rose 19 dB, flat, while the radio transmitted,
// with no carrier in it. The capture must say where the span's strongest
// signal was when the slice does not hold it, and stay quiet when it does.
func TestCaptureSpanNamesASignalOutsideTheSlice(t *testing.T) {
	const (
		rate  = 240_000.0
		tuned = 448_400_000
	)
	slice := []spanSlice{{offsetHz: 50_000, widthHz: 48_000}}
	run := func(offsetHz, amp, dc float64) spanResult {
		rng := rand.New(rand.NewSource(int64(offsetHz) + 7))
		// Keyed for 0.6 s in the middle of a 2 s capture: a look every
		// 100 ms must catch it.
		iq := spanTestStream(rng, rate, 2.0, offsetHz, amp, 0.7, 1.3, 0.003, dc)
		p := newSpanProbe(rate)
		for i := 0; i < len(iq); i += 4096 {
			p.feed(iq[i:min(i+4096, len(iq))])
		}
		return p.result(slice)
	}

	// Outside the slice: named, with a warning.
	out := run(-90_000, 0.3, 0)
	if !out.missedSlice() {
		t.Fatalf("a carrier 90 kHz below the tuner (140 kHz from the slice) was not reported as missed: %+v", out)
	}
	if math.Abs(out.PeakOffsetHz-(-90_000)) > 3000 {
		t.Fatalf("strongest signal placed at %+.0f Hz, want -90000", out.PeakOffsetHz)
	}
	info, warn := spanReport(out, tuned, slice)
	if !strings.Contains(warn, "span is at 448.3") || !strings.Contains(warn, "slice (448.4500 MHz ± 24.0 kHz)") {
		t.Fatalf("warning does not name the signal and the slice:\n%s", warn)
	}
	if !strings.Contains(info, "outside the slice") {
		t.Fatalf("info line: %q", info)
	}

	// Inside the slice: an information line, no warning.
	in := run(52_000, 0.3, 0)
	if in.missedSlice() || !in.InSlice {
		t.Fatalf("a carrier inside the slice was reported as missed: %+v", in)
	}
	if info, warn := spanReport(in, tuned, slice); warn != "" || !strings.Contains(info, "inside the slice") {
		t.Fatalf("carrier in the slice: info %q, warning %q", info, warn)
	}

	// Noise and the tuner's own DC line: nothing to report.
	quiet := run(0, 0, 0.05)
	if info, warn := spanReport(quiet, tuned, slice); info != "" || warn != "" {
		t.Fatalf("noise plus a DC line produced a report: %q / %q (%+v)", info, warn, quiet)
	}
}

// TestCaptureSidecarCarriesTheSpanCheck: the console lines may never reach
// whoever is sent the file, so the sidecar records them (#1261: the
// reporter posted the file and its sidecar, not the terminal).
func TestCaptureSidecarCarriesTheSpanCheck(t *testing.T) {
	const rate = 240_000.0
	rng := rand.New(rand.NewSource(3))
	iq := spanTestStream(rng, rate, 1.0, -90_000, 0.3, 0.2, 0.8, 0.003, 0)
	ddc := ccdecoder.NewDownconverterWithOffset(rate, 48_000, 50_000)
	_, probe, err := captureStream(context.Background(), io.Discard, siglab.FormatS16, chunksOf(iq, 4096), uint32(rate), 1.0, ddc)
	if err != nil {
		t.Fatal(err)
	}
	r := probe.span.result([]spanSlice{{offsetHz: 50_000, widthHz: 48_000}})
	c := captureCheckFor(probe, r, 448_400_000)
	if c.SpanPeakHz < 448_307_000 || c.SpanPeakHz > 448_313_000 || c.SpanPeakInSlice || c.SpanPeakDB < spanPeakMinDB {
		t.Fatalf("sidecar check %+v, want the 448.310 MHz carrier outside the slice", c)
	}
}
