package listen

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
)

// fmCarrier is a unit-free FM signal: a carrier offHz from the stream's
// centre, frequency-modulated by a toneHz sine to ±devHz, at amplitude amp.
func fmCarrier(rateHz, offHz, toneHz, devHz, amp float64, n int) []complex64 {
	out := make([]complex64, n)
	beta := devHz / toneHz
	for i := range out {
		t := float64(i) / rateHz
		// The integral of dev*cos(2π·tone·t) is (dev/tone)*sin(2π·tone·t).
		ph := 2*math.Pi*offHz*t + beta*math.Sin(2*math.Pi*toneHz*t)
		out[i] = complex(float32(amp*math.Cos(ph)), float32(amp*math.Sin(ph)))
	}
	return out
}

// amCarrier is a carrier offHz from centre, amplitude-modulated to the given
// depth by a toneHz sine.
func amCarrier(rateHz, offHz, toneHz, depth, amp float64, n int) []complex64 {
	out := make([]complex64, n)
	for i := range out {
		t := float64(i) / rateHz
		a := amp * (1 + depth*math.Sin(2*math.Pi*toneHz*t))
		ph := 2 * math.Pi * offHz * t
		out[i] = complex(float32(a*math.Cos(ph)), float32(a*math.Sin(ph)))
	}
	return out
}

// tones is a sum of unmodulated carriers at the given frequencies.
func tones(rateHz, amp float64, n int, freqsHz ...float64) []complex64 {
	out := make([]complex64, n)
	for i := range out {
		t := float64(i) / rateHz
		var re, im float64
		for _, f := range freqsHz {
			ph := 2 * math.Pi * f * t
			re += amp * math.Cos(ph)
			im += amp * math.Sin(ph)
		}
		out[i] = complex(float32(re), float32(im))
	}
	return out
}

func addTo(dst, src []complex64) {
	for i := range dst {
		dst[i] += src[i]
	}
}

// run feeds iq through rx in chunks of chunk samples at a fixed offset.
func run(rx *Receiver, iq []complex64, offHz float64, chunk int) []int16 {
	var out, buf []int16
	for i := 0; i < len(iq); i += chunk {
		end := i + chunk
		if end > len(iq) {
			end = len(iq)
		}
		buf = rx.Process(buf, iq[i:end], offHz)
		out = append(out, buf...)
	}
	return out
}

// toneLevel is the amplitude of the freqHz component of pcm as a fraction of
// full scale, by projection onto that frequency.
func toneLevel(pcm []int16, rateHz, freqHz float64) float64 {
	var acc complex128
	for i, s := range pcm {
		ph := -2 * math.Pi * freqHz * float64(i) / rateHz
		acc += complex(float64(s), 0) * cmplx.Rect(1, ph)
	}
	return 2 * cmplx.Abs(acc) / float64(len(pcm)) / 32768
}

// rmsLevel is pcm's RMS as a fraction of full scale.
func rmsLevel(pcm []int16) float64 {
	var sum float64
	for _, s := range pcm {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum/float64(len(pcm))) / 32768
}

// crossingHz estimates pcm's frequency from its upward zero crossings.
func crossingHz(pcm []int16, rateHz float64) float64 {
	first, last, count := -1, -1, 0
	for i := 1; i < len(pcm); i++ {
		if pcm[i-1] < 0 && pcm[i] >= 0 {
			if first < 0 {
				first = i
			}
			last = i
			count++
		}
	}
	if count < 2 {
		return 0
	}
	return float64(count-1) * rateHz / float64(last-first)
}

// settled drops the start of pcm, where the filters are still filling, and
// trims what is left to a whole number of periods of a tone with the given
// number of samples per period, so a projection onto it does not leak.
func settled(pcm []int16, skip, period int) []int16 {
	if skip > len(pcm) {
		skip = len(pcm)
	}
	pcm = pcm[skip:]
	return pcm[:len(pcm)-len(pcm)%period]
}

func mustNew(t *testing.T, opts Options) *Receiver {
	t.Helper()
	rx, err := New(opts)
	if err != nil {
		t.Fatalf("New(%+v): %v", opts, err)
	}
	return rx
}

func dB(ratio float64) float64 { return 20 * math.Log10(ratio) }

// A carrier with a 1 kHz tone, 300 kHz off the centre of a 2.4 MS/s stream,
// comes out as that tone at the level its deviation or depth calls for.
func TestReceiverRecoversATone(t *testing.T) {
	const (
		rate = 2_400_000
		off  = 300_000
		tone = 1_000
		amp  = 0.3
	)
	cases := []struct {
		name    string
		mode    Mode
		iq      func(n int) []complex64
		audio   uint32
		seconds float64 // of IQ fed in
		settle  float64 // seconds of audio left out of the measurement
		lo, hi  float64 // expected tone level, fraction of full scale
	}{
		// ±2.5 kHz is half of narrow FM's reference deviation: 0.35.
		{"nfm", ModeNFM, func(n int) []complex64 { return fmCarrier(rate, off, tone, 2_500, amp, n) },
			16_000, 0.4, 0.15, 0.32, 0.37},
		// Full deviation is 0.7, less 0.4 dB of 50 µs de-emphasis at 1 kHz.
		{"wfm", ModeWFM, func(n int) []complex64 { return fmCarrier(rate, off, tone, 75_000, amp, n) },
			32_000, 0.4, 0.15, 0.63, 0.70},
		// 50 % modulation is half of 0.7. The detector's carrier estimate
		// starts from one sample of a modulated envelope, up to half off,
		// and closes on the carrier with a 100 ms time constant: half a
		// second leaves under 1 % of that.
		{"am", ModeAM, func(n int) []complex64 { return amCarrier(rate, off, tone, 0.5, amp, n) },
			16_000, 0.8, 0.5, 0.33, 0.37},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rx := mustNew(t, Options{SampleRateHz: rate, Mode: tc.mode})
			if got := rx.AudioRateHz(); got != tc.audio {
				t.Fatalf("audio rate = %d, want %d", got, tc.audio)
			}
			pcm := run(rx, tc.iq(int(tc.seconds*rate)), off, 16384)
			ar := float64(tc.audio)
			body := settled(pcm, int(tc.settle*ar), int(ar)/tone)
			if hz := crossingHz(body, ar); math.Abs(hz-tone) > 2 {
				t.Errorf("tone frequency = %.1f Hz, want %d", hz, tone)
			}
			level := toneLevel(body, ar, tone)
			if level < tc.lo || level > tc.hi {
				t.Errorf("tone level = %.3f of full scale, want %.2f to %.2f", level, tc.lo, tc.hi)
			}
			// Nearly all of the output is that tone: nothing else was let
			// in or made on the way.
			if total := rmsLevel(body) * math.Sqrt2; total > level*1.02 {
				t.Errorf("output is %.3f of full scale as a sine but only %.3f of it is the tone", total, level)
			}
		})
	}
}

// An AM listen does not open with a thump: the detector is not started on
// the filters' first, near-empty output, which it would take for the carrier
// level. From the first sample the audio stays near what 50 % modulation
// calls for, at the start of the stream and again after a spell out of span.
func TestReceiverAMStartsCleanly(t *testing.T) {
	const (
		rate = 2_400_000
		off  = 300_000
		n    = rate / 5
	)
	iq := amCarrier(rate, off, 1_000, 0.5, 0.3, n)
	rx := mustNew(t, Options{SampleRateHz: rate, Mode: ModeAM})
	peak := func(pcm []int16) float64 {
		var p float64
		for _, s := range pcm {
			p = math.Max(p, math.Abs(float64(s))/32768)
		}
		return p
	}
	// 50 % modulation is 0.35. A carrier estimate set on a modulation peak
	// or trough puts an offset of up to a third of full scale on top until
	// the high-pass has taken it out; a detector started on an empty filter
	// sits on the clamp at full scale.
	if p := peak(run(rx, iq, off, 16384)); p > 0.8 || p < 0.2 {
		t.Errorf("peak %.2f of full scale at the start of an AM listen, want 0.2 to 0.8", p)
	}
	run(rx, iq[:n/4], 0.49*rate, 16384)
	if p := peak(run(rx, iq, off, 16384)); p > 0.8 || p < 0.2 {
		t.Errorf("peak %.2f of full scale after coming back into span, want 0.2 to 0.8", p)
	}
}

// Two carriers either side of the tuned frequency: upper sideband hears the
// one above it and not the one below, lower sideband the reverse.
func TestReceiverSidebands(t *testing.T) {
	const (
		rate  = 2_400_000
		off   = 300_000
		above = 1_000 // Hz above the tuned frequency
		below = 1_500 // Hz below it
		n     = rate * 6 / 10
	)
	iq := tones(rate, 0.01, n, off+above, off-below)
	for _, tc := range []struct {
		mode         Mode
		want, reject float64
	}{
		{ModeUSB, above, below},
		{ModeLSB, below, above},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			rx := mustNew(t, Options{SampleRateHz: rate, Mode: tc.mode})
			ar := float64(rx.AudioRateHz())
			if ar != 16_000 {
				t.Fatalf("audio rate = %v, want 16000", ar)
			}
			// 32 samples is a whole number of periods of both tones.
			body := settled(run(rx, iq, off, 16384), int(0.3*ar), 32)
			if hz := crossingHz(body, ar); math.Abs(hz-tc.want) > 2 {
				t.Errorf("audio frequency = %.1f Hz, want %.0f", hz, tc.want)
			}
			want, reject := toneLevel(body, ar, tc.want), toneLevel(body, ar, tc.reject)
			// The gain control holds the peaks near its reference.
			if want < 0.3 || want > 0.6 {
				t.Errorf("wanted sideband at %.3f of full scale, want 0.3 to 0.6", want)
			}
			if rej := dB(want / reject); rej < 30 {
				t.Errorf("opposite sideband only %.1f dB down, want at least 30", rej)
			} else {
				t.Logf("opposite sideband %.1f dB down", rej)
			}
		})
	}
}

// The stream is at the rate the receiver reports: so many seconds of IQ make
// that many seconds of audio, at every SDR rate and for every mode.
func TestReceiverAudioRateIsExact(t *testing.T) {
	for _, rate := range []float64{2_400_000, 2_048_000, 4_800_000} {
		for _, mode := range Modes() {
			rx := mustNew(t, Options{SampleRateHz: rate, Mode: mode})
			want := uint32(16_000)
			if mode == ModeWFM {
				want = 32_000
			}
			if got := rx.AudioRateHz(); got != want {
				t.Errorf("%.0f S/s %s: audio rate = %d, want %d", rate, mode, got, want)
				continue
			}
			// A fifth of a second, in chunks that divide nothing evenly.
			n := int(rate) / 5
			pcm := run(rx, make([]complex64, n), 0, 10_007)
			if d := len(pcm) - int(want)/5; d < -1 || d > 1 {
				t.Errorf("%.0f S/s %s: %d samples from 0.2 s of IQ, want %d (decimation %d, channel %.0f Hz)",
					rate, mode, len(pcm), int(want)/5, rx.Decimation(), rx.ChannelRateHz())
			}
		}
	}
}

// An SDR rate no ratio within reach brings to the nominal audio rate: the
// receiver reports the rate it really produces instead of the nominal one.
func TestReceiverReportsAnInexactAudioRate(t *testing.T) {
	// 16000/16062 is 1 - 1/259: the nearest ratio with terms inside the
	// resampler's limit is 1/1, and a stream this slow leaves no decimation
	// to choose from.
	const rate = 16_062
	rx := mustNew(t, Options{SampleRateHz: rate, Mode: ModeNFM})
	if got := rx.AudioRateHz(); got != rate {
		t.Fatalf("audio rate = %d for a %d S/s stream, want %d", got, rate, rate)
	}
	pcm := run(rx, make([]complex64, rate*2), 0, 1_000)
	if len(pcm) != rate*2 {
		t.Errorf("%d samples from 2 s of IQ, want %d at the reported rate", len(pcm), rate*2)
	}

	// An SDR-rate stream has a range of decimations to choose from and
	// comes within a fraction of a hertz whatever its rate. This one has
	// nothing in common with the audio rate: no ratio is exact, the one
	// chosen is within half a hertz, and the count of samples agrees with
	// the rate reported.
	const odd = 2_400_007
	rx = mustNew(t, Options{SampleRateHz: odd, Mode: ModeNFM})
	if got := rx.AudioRateHz(); got != 16_000 {
		t.Fatalf("audio rate = %d for a %d S/s stream, want 16000", got, odd)
	}
	if p := planRates(odd, 48_000, 16_000); p.audioRate == 16_000 || math.Abs(p.audioRate-16_000) > 0.5 {
		t.Errorf("plan for %d S/s makes %.4f Hz, want within half a hertz of 16000 and not exactly it", odd, p.audioRate)
	}
	pcm = run(rx, make([]complex64, odd/2), 0, 16384)
	if d := len(pcm) - 8_000; d < -1 || d > 1 {
		t.Errorf("%d samples from 0.5 s of IQ, want 8000", len(pcm))
	}
}

// A carrier 25 kHz up the band and 20 dB stronger, with its own tone, stays
// out of narrow FM audio: without the channel filter it would capture the
// discriminator outright.
func TestReceiverRejectsAStrongNeighbour(t *testing.T) {
	const (
		rate    = 2_400_000
		off     = 300_000
		n       = rate * 4 / 10
		tone    = 1_000
		theirs  = 1_600
		boundDb = 50
	)
	iq := fmCarrier(rate, off, tone, 2_500, 0.05, n)
	addTo(iq, fmCarrier(rate, off+25_000, theirs, 2_500, 0.5, n))
	rx := mustNew(t, Options{SampleRateHz: rate, Mode: ModeNFM})
	// 80 samples is a whole number of periods of both tones at 16 kHz.
	body := settled(run(rx, iq, off, 16384), 2_400, 80)
	ours, leak := toneLevel(body, 16_000, tone), toneLevel(body, 16_000, theirs)
	if ours < 0.32 || ours > 0.37 {
		t.Errorf("wanted tone at %.3f of full scale, want 0.32 to 0.37", ours)
	}
	if down := dB(ours / leak); down < boundDb {
		t.Errorf("the neighbour's tone is only %.1f dB under the wanted one, want at least %d", down, boundDb)
	} else {
		t.Logf("neighbour's tone %.1f dB under the wanted one", down)
	}
	if total := rmsLevel(body) * math.Sqrt2; total > ours*1.02 {
		t.Errorf("output is %.3f of full scale as a sine but only %.3f of it is the wanted tone", total, ours)
	}
}

// The SDR is retuned half-way through: the wanted carrier is now somewhere
// else in the span, the caller says where, and the audio carries on.
func TestReceiverFollowsAChangedOffset(t *testing.T) {
	const (
		rate = 2_400_000
		half = rate * 3 / 10
		tone = 1_000
	)
	rx := mustNew(t, Options{SampleRateHz: rate, Mode: ModeNFM})
	before := run(rx, fmCarrier(rate, 300_000, tone, 2_500, 0.3, half), 300_000, 16384)
	after := run(rx, fmCarrier(rate, -200_000, tone, 2_500, 0.3, half), -200_000, 16384)
	for name, pcm := range map[string][]int16{"before the retune": before, "after the retune": after} {
		body := settled(pcm, 1_600, 16)
		if hz := crossingHz(body, 16_000); math.Abs(hz-tone) > 2 {
			t.Errorf("%s: tone frequency = %.1f Hz, want %d", name, hz, tone)
		}
		if level := toneLevel(body, 16_000, tone); level < 0.32 || level > 0.37 {
			t.Errorf("%s: tone level = %.3f of full scale, want 0.32 to 0.37", name, level)
		}
	}
}

// A wanted frequency past the edge of the span gives silence, sample for
// sample what the chunk would have produced, and audio again once it is back
// inside.
func TestReceiverIsSilentOutOfSpan(t *testing.T) {
	const (
		rate = 2_400_000
		n    = rate * 3 / 10
	)
	if !InSpan(0.47*rate, rate) || !InSpan(-0.47*rate, rate) || InSpan(0.471*rate, rate) || InSpan(0, 0) {
		t.Fatal("InSpan does not put the edge at ±0.47 of the sample rate")
	}
	iq := fmCarrier(rate, 300_000, 1_000, 2_500, 0.3, n)

	ref := mustNew(t, Options{SampleRateHz: rate, Mode: ModeNFM})
	inSpan := run(ref, iq, 300_000, 16384)

	rx := mustNew(t, Options{SampleRateHz: rate, Mode: ModeNFM})
	out := run(rx, iq, 0.48*rate, 16384)
	if len(out) != len(inSpan) {
		t.Fatalf("%d samples out of span, %d in span from the same IQ", len(out), len(inSpan))
	}
	for i, s := range out {
		if s != 0 {
			t.Fatalf("sample %d = %d out of span, want silence", i, s)
		}
	}

	// Back in span: audio. Then out again: it fades within a few
	// milliseconds and stays silent.
	back := settled(run(rx, iq, 300_000, 16384), 1_600, 16)
	if level := toneLevel(back, 16_000, 1_000); level < 0.32 || level > 0.37 {
		t.Errorf("tone level back in span = %.3f of full scale, want 0.32 to 0.37", level)
	}
	gone := run(rx, iq, -0.6*rate, 16384)
	for i, s := range gone[160:] {
		if s != 0 {
			t.Fatalf("sample %d = %d after leaving the span again, want silence", i+160, s)
		}
	}
}

// The PCM does not depend on how the IQ is cut into chunks.
func TestReceiverIsChunkSizeInvariant(t *testing.T) {
	const (
		rate = 2_400_000
		off  = -450_000
		n    = rate / 10
	)
	// A carrier with FM and AM on it plus noise gives every mode something
	// to demodulate.
	iq := fmCarrier(rate, off, 700, 2_000, 0.2, n)
	rng := rand.New(rand.NewSource(1))
	for i := range iq {
		t := float64(i) / rate
		a := float32(1 + 0.3*math.Sin(2*math.Pi*440*t))
		iq[i] = complex(real(iq[i])*a+float32(rng.NormFloat64())*0.01, imag(iq[i])*a+float32(rng.NormFloat64())*0.01)
	}
	for _, mode := range Modes() {
		small := run(mustNew(t, Options{SampleRateHz: rate, Mode: mode}), iq, off, 1_000)
		large := run(mustNew(t, Options{SampleRateHz: rate, Mode: mode}), iq, off, 16_384)
		if len(small) != len(large) {
			t.Errorf("%s: %d samples from 1000-sample chunks, %d from 16384-sample chunks", mode, len(small), len(large))
			continue
		}
		var energy float64
		for i := range small {
			energy += float64(small[i]) * float64(small[i])
			if small[i] != large[i] {
				t.Errorf("%s: sample %d is %d from 1000-sample chunks and %d from 16384-sample chunks",
					mode, i, small[i], large[i])
				break
			}
		}
		if energy == 0 {
			t.Errorf("%s: the comparison ran on silence", mode)
		}
	}
}

// Broadcast FM's de-emphasis follows the time constant asked for, and the
// 19 kHz stereo pilot does not fold into the audio.
func TestReceiverBroadcastFMAudio(t *testing.T) {
	const (
		rate = 2_400_000
		off  = 300_000
		n    = rate * 3 / 10
	)
	level := func(us int, toneHz float64) float64 {
		rx := mustNew(t, Options{SampleRateHz: rate, Mode: ModeWFM, DeemphasisUs: us})
		pcm := run(rx, fmCarrier(rate, off, toneHz, 30_000, 0.3, n), off, 16384)
		return toneLevel(settled(pcm, 4_800, 32), 32_000, toneHz)
	}
	// A single-pole low-pass at 1/(2π·τ): 0.303 at 10 kHz for 50 µs and
	// 0.208 for 75 µs, against 0.995 and 0.989 at 500 Hz.
	for _, tc := range []struct {
		us   int
		want float64
	}{{50, 0.303 / 0.995}, {75, 0.208 / 0.989}} {
		got := level(tc.us, 10_000) / level(tc.us, 500)
		if math.Abs(got-tc.want) > 0.1*tc.want {
			t.Errorf("%d µs: 10 kHz comes out at %.3f of the 500 Hz level, want %.3f", tc.us, got, tc.want)
		}
	}

	// A 1 kHz programme tone plus the pilot, each as its own share of the
	// deviation. At 32 kHz the pilot would land on 13 kHz.
	iq := make([]complex64, n)
	for i := range iq {
		t := float64(i) / rate
		ph := 2*math.Pi*off*t + 60.0*math.Sin(2*math.Pi*1_000*t) + (7_500.0/19_000.0)*math.Sin(2*math.Pi*19_000*t)
		iq[i] = complex(float32(0.3*math.Cos(ph)), float32(0.3*math.Sin(ph)))
	}
	rx := mustNew(t, Options{SampleRateHz: rate, Mode: ModeWFM})
	body := settled(run(rx, iq, off, 16384), 4_800, 32)
	programme, folded := toneLevel(body, 32_000, 1_000), toneLevel(body, 32_000, 13_000)
	if down := dB(programme / folded); down < 60 {
		t.Errorf("the pilot folds to 13 kHz only %.1f dB under the programme tone, want at least 60", down)
	} else {
		t.Logf("folded pilot %.1f dB under the programme tone", down)
	}
}

// Audio past full scale is held at the rail, never wrapped to the other one.
func TestReceiverClampsAtFullScale(t *testing.T) {
	for in, want := range map[float32]float32{
		0: 0, 1234.5: 1234.5, -1234.5: -1234.5,
		32767: 32767, 32768: 32767, 1e9: 32767, float32(math.Inf(1)): 32767,
		-32768: -32768, -32769: -32768, -1e9: -32768, float32(math.Inf(-1)): -32768,
		float32(math.NaN()): 0,
	} {
		if got := clampPCM(in); got != want {
			t.Errorf("clampPCM(%v) = %v, want %v", in, got, want)
		}
	}

	// Noise at the ADC's rails, the loudest input there is: narrow FM's
	// discriminator swings far past the reference deviation on it, so the
	// clamp is what bounds the output.
	const rate = 2_400_000
	rng := rand.New(rand.NewSource(7))
	iq := make([]complex64, rate/5)
	for i := range iq {
		iq[i] = complex(float32(rng.Float64()*2-1), float32(rng.Float64()*2-1))
	}
	for _, mode := range Modes() {
		pcm := run(mustNew(t, Options{SampleRateHz: rate, Mode: mode}), iq, 100_000, 16384)
		var rails int
		for _, s := range pcm {
			if s == math.MaxInt16 || s == math.MinInt16 {
				rails++
			}
		}
		if len(pcm) == 0 || rmsLevel(pcm) == 0 {
			t.Errorf("%s: no audio from full-scale noise", mode)
		}
		if mode == ModeNFM && rails == 0 {
			t.Errorf("nfm: full-scale noise never reached the clamp, so this test does not exercise it")
		}
		t.Logf("%s: %d of %d samples at a rail, RMS %.2f of full scale", mode, rails, len(pcm), rmsLevel(pcm))
	}
}

func TestParseModeAndOptions(t *testing.T) {
	for in, want := range map[string]Mode{"nfm": ModeNFM, " WFM ": ModeWFM, "Am": ModeAM, "usb": ModeUSB, "LSB": ModeLSB} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "fm", "cw", "nfm,wfm"} {
		if _, err := ParseMode(bad); err == nil {
			t.Errorf("ParseMode(%q) accepted", bad)
		}
	}
	for _, bad := range []Options{
		{SampleRateHz: 2_400_000, Mode: "fm"},
		{SampleRateHz: 0, Mode: ModeNFM},
		{SampleRateHz: math.Inf(1), Mode: ModeNFM},
		{SampleRateHz: 2_400_000, Mode: ModeWFM, DeemphasisUs: 60},
		// 48 kHz cannot hold a broadcast FM channel.
		{SampleRateHz: 48_000, Mode: ModeWFM},
		{SampleRateHz: 8_000, Mode: ModeNFM},
	} {
		if _, err := New(bad); err == nil {
			t.Errorf("New(%+v) accepted", bad)
		}
	}
	// A stream already at a channel's rate needs no decimation.
	if rx := mustNew(t, Options{SampleRateHz: 48_000, Mode: ModeAM}); rx.Decimation() != 1 || rx.AudioRateHz() != 16_000 {
		t.Errorf("48 kS/s AM: decimation %d, audio %d Hz; want 1 and 16000", rx.Decimation(), rx.AudioRateHz())
	}
}

// The rate plan for the SDR rates in use: a channel rate inside the mode's
// range and an exact audio ratio.
func TestPlanRates(t *testing.T) {
	for _, tc := range []struct {
		in, chanHz, audioHz float64
		decim, l, m         int
	}{
		{2_400_000, 48_000, 16_000, 50, 1, 3},
		{2_048_000, 48_000, 16_000, 32, 1, 4},
		{4_800_000, 48_000, 16_000, 100, 1, 3},
		{2_400_000, 240_000, 32_000, 10, 2, 15},
		{2_048_000, 240_000, 32_000, 8, 1, 8},
		// 15:1 to 320 kHz and then 1/10, simpler than 20:1 to 240 kHz and
		// then 2/15.
		{4_800_000, 240_000, 32_000, 15, 1, 10},
		{2_400_000, 16_000, 16_000, 150, 1, 1},
		{250_000, 240_000, 32_000, 1, 16, 125},
	} {
		p := planRates(tc.in, tc.chanHz, tc.audioHz)
		if p.decim != tc.decim || p.l != tc.l || p.m != tc.m || p.audioRate != tc.audioHz {
			t.Errorf("planRates(%.0f, %.0f, %.0f) = decimation %d, %d/%d, audio %v; want %d, %d/%d, %v",
				tc.in, tc.chanHz, tc.audioHz, p.decim, p.l, p.m, p.audioRate, tc.decim, tc.l, tc.m, tc.audioHz)
		}
	}
	// Every whole-number rate an SDR here runs at reaches both audio rates
	// exactly.
	for _, in := range []float64{200_000, 250_000, 1_024_000, 1_920_000, 2_500_000, 2_880_000, 3_000_000, 3_200_000, 6_000_000, 6_250_000, 10_000_000} {
		for _, spec := range modeSpecs {
			if in < spec.minInHz {
				continue
			}
			p := planRates(in, spec.chanHz, spec.audioHz)
			if p.audioRate != spec.audioHz {
				t.Errorf("planRates(%.0f, %.0f, %.0f): audio %v by %d/%d after decimation %d, want exact",
					in, spec.chanHz, spec.audioHz, p.audioRate, p.l, p.m, p.decim)
			}
			if in >= spec.chanHz && (p.chanRate < spec.chanHz || p.chanRate > spec.chanHz*chanRateSlack) {
				t.Errorf("planRates(%.0f, %.0f, %.0f): channel rate %.0f outside the mode's range",
					in, spec.chanHz, spec.audioHz, p.chanRate)
			}
		}
	}
}

func benchmarkReceiver(b *testing.B, mode Mode) {
	const rate = 2_400_000
	rx, err := New(Options{SampleRateHz: rate, Mode: mode})
	if err != nil {
		b.Fatal(err)
	}
	iq := fmCarrier(rate, 300_000, 1_000, 2_500, 0.3, 16384)
	var pcm []int16
	b.SetBytes(int64(len(iq)) * 8)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pcm = rx.Process(pcm, iq, 300_000)
	}
	// Seconds of IQ per second of CPU: above 1 is faster than real time.
	b.ReportMetric(float64(b.N)*float64(len(iq))/rate/b.Elapsed().Seconds(), "x-realtime")
}

func BenchmarkReceiverNFM(b *testing.B) { benchmarkReceiver(b, ModeNFM) }
func BenchmarkReceiverWFM(b *testing.B) { benchmarkReceiver(b, ModeWFM) }
func BenchmarkReceiverUSB(b *testing.B) { benchmarkReceiver(b, ModeUSB) }
