package receiver

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
)

// voiceOptions is the voice chain's receiver configuration
// (composer.runTETRAVoiceChain), at rateHz.
func voiceOptions(rateHz float64, sink func([]uint8, int)) Options {
	return Options{
		SampleRateHz:        rateHz,
		DibitSink:           sink,
		ClockMode:           ClockGardner,
		GardnerGain:         0.005,
		EnableAFC:           true,
		EnableChannelFilter: true,
		EnableEqualizer:     true,
		EnableDCBlock:       true,
	}
}

// dibitsAt runs iq through a voice-chain receiver built for rateHz, in chunks
// of chunk samples.
func dibitsAt(iq []complex64, rateHz float64, chunk int) (*Receiver, []uint8) {
	var got []uint8
	rx := New(voiceOptions(rateHz, func(d []uint8, _ int) { got = append(got, d...) }))
	for i := 0; i < len(iq); i += chunk {
		rx.Process(iq[i:min(i+chunk, len(iq))])
	}
	return rx, got
}

// matchFraction is the share of got's last 60 % that equals want at one lag
// (the receiver's filter and AFC delay), searched over ±300 dibits. A timing
// loop that slips cannot hold one lag, so it scores near chance (0.25).
func matchFraction(got, want []uint8) float64 {
	start := len(got) * 4 / 10
	best := 0
	for lag := -300; lag <= 300; lag++ {
		m := 0
		for i := start; i < len(got); i++ {
			if j := i + lag; j >= 0 && j < len(want) && got[i] == want[j] {
				m++
			}
		}
		best = max(best, m)
	}
	if len(got) <= start {
		return 0
	}
	return float64(best) / float64(len(got)-start)
}

// withNoise adds white noise at snrDB below the stream's own power: the
// blind equalizer is defined only against a noise floor.
func withNoise(iq []complex64, snrDB float64, seed int64) []complex64 {
	var p float64
	for _, s := range iq {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	sigma := math.Sqrt(p / float64(len(iq)) / math.Pow(10, snrDB/10) / 2)
	r := rand.New(rand.NewSource(seed))
	out := make([]complex64, len(iq))
	for i, s := range iq {
		out[i] = s + complex(float32(r.NormFloat64()*sigma), float32(r.NormFloat64()*sigma))
	}
	return out
}

// TestReceiverDecodesAtAnyChannelRate is the issue #1438 regression for
// TETRA. The receiver built every stage, the timing loop included, for the
// channel rate's samples per symbol ROUNDED to a whole number. Only the
// control-channel path hands it exactly 144 kHz. A voice chain's front end
// divides the SDR rate by a whole number, and a wideband voice tap is 48 kHz,
// so the receiver was handed 8.33, 8.13, 8.17, 8.05, 13.9 or 2.67 samples per
// symbol, ran its loop for 8, 8, 8, 8, 14 or 3, and decoded noise: on the old
// receiver every case below but the first scores at chance.
func TestReceiverDecodesAtAnyChannelRate(t *testing.T) {
	rng := rand.New(rand.NewSource(1438))
	want := make([]uint8, 3*18000)
	for i := range want {
		want[i] = uint8(rng.Intn(4))
	}
	clean := demod.ModulatePiOver4DQPSK(want, 8, 8, 0.35, math.Pi/4)
	for _, tc := range []struct {
		name      string
		rateHz    float64
		resampled bool
	}{
		{"the control-channel rate", 144_000, false},
		{"2.4 MS/s voice SDR (/16)", 2_400_000.0 / 16, true},
		{"3 MS/s voice SDR (/20)", 3_000_000.0 / 20, true},
		{"2.048 MS/s voice SDR (/14)", 2_048_000.0 / 14, true},
		{"2.5 MS/s voice SDR (/17)", 2_500_000.0 / 17, true},
		{"6 MS/s voice SDR (/41)", 6_000_000.0 / 41, true},
		{"10 MS/s voice SDR (/69)", 10_000_000.0 / 69, true},
		{"250 kS/s voice SDR (passed through)", 250_000, true},
		{"48 kHz wideband voice tap", 48_000, true},
		{"a tap 594 ppm low (an approximated ratio)", 144_000 * (1 - 594e-6), true},
		{"a tap 150 ppm high (under the resampling threshold)", 144_000 * (1 + 150e-6), false},
	} {
		iq := clean
		if tc.rateHz != 144_000 {
			iq = demod.SampledAt(clean, 144_000, tc.rateHz)
		}
		iq = withNoise(iq, 30, 9)
		for _, chunk := range []int{4096, 367} {
			rx, got := dibitsAt(iq, tc.rateHz, chunk)
			if d := rx.DemodRateHz(); (d != tc.rateHz) != tc.resampled {
				t.Errorf("%s (%.1f Hz): demodulated at %.1f Hz, resampled=%v, want resampled=%v", tc.name, tc.rateHz, d, d != tc.rateHz, tc.resampled)
			} else if tc.resampled && math.Abs(d/144_000-1) > 2e-6 {
				t.Errorf("%s (%.1f Hz): demodulated at %.1f Hz, want 144000", tc.name, tc.rateHz, d)
			}
			// The AFC holds back up to a block, so a few hundred dibits short
			// is expected; a loop at the wrong rate emits whole percents more
			// or fewer.
			if n := len(got); n < len(want)-1000 || n > len(want) {
				t.Errorf("%s (%.1f Hz), chunk %d: %d dibits from %d sent", tc.name, tc.rateHz, chunk, n, len(want))
				continue
			}
			if f := matchFraction(got, want); f < 0.995 {
				t.Errorf("%s (%.1f Hz), chunk %d: %.1f %% of dibits right, want 99.5 or more (chance is 25)", tc.name, tc.rateHz, chunk, 100*f)
			}
		}
	}
}

// TestReceiverLeavesAWholeNumberOfSamplesAlone: a stream already at a whole
// number of samples per symbol is demodulated at its own rate, whatever the
// number, as before.
func TestReceiverLeavesAWholeNumberOfSamplesAlone(t *testing.T) {
	for _, rateHz := range []float64{72_000, 144_000, 288_000} {
		rx := New(voiceOptions(rateHz, func([]uint8, int) {}))
		if d := rx.DemodRateHz(); d != rateHz {
			t.Errorf("%.0f Hz (%.0f samples per symbol): demodulated at %.1f Hz, want it left alone", rateHz, rateHz/SymbolRate, d)
		}
	}
}

// TestOffRateResamplerPassesTheWholeChannel pins the tightest resampling
// case against the TETRA channel: at 3/1 from a 48 kHz tap the prototype's
// transition band is nearest the channel edge (12.15 kHz). A tone at the
// edge must come through at the level of one near the centre, and the
// tone's first image (48 kHz minus the tone) must not.
func TestOffRateResamplerPassesTheWholeChannel(t *testing.T) {
	level := func(toneHz, measureHz float64) float64 {
		const n = 48_000
		in := make([]complex64, n)
		for i := range in {
			s, c := math.Sincos(2 * math.Pi * toneHz * float64(i) / 48_000)
			in[i] = complex(float32(c), float32(s))
		}
		out := dsp.NewResampler(3, 1, resampleTapsPerBranch, resampleKaiserBeta).Process(nil, in)
		var re, im float64
		for i, s := range out[1000 : len(out)-1000] {
			sn, cs := math.Sincos(-2 * math.Pi * measureHz * float64(i+1000) / 144_000)
			re += float64(real(s))*cs - float64(imag(s))*sn
			im += float64(real(s))*sn + float64(imag(s))*cs
		}
		return 20 * math.Log10(math.Hypot(re, im)/float64(len(out)-2000))
	}
	centre := level(1_000, 1_000)
	for _, hz := range []float64{-12_150, 12_150} {
		if d := level(hz, hz) - centre; math.Abs(d) > 0.05 {
			t.Errorf("a tone at %+.0f Hz comes through %+.3f dB against one at 1 kHz, want within 0.05", hz, d)
		}
	}
	if img := level(12_150, 12_150-48_000) - centre; img > -60 {
		t.Errorf("the image of a 12.15 kHz tone is %.1f dB against the tone, want under -60", img)
	}
}
