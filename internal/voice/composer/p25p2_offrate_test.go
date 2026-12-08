package composer

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// modulateHDQPSKAt is the H-DQPSK waveform of dibits at sps samples per
// symbol, for an sps too large to filter a zero-stuffed stream with: each
// symbol adds its own root-raised-cosine pulse. The phase steps are the
// standard's (dibit 0..3: +π/4, +3π/4, −π/4, −3π/4), stated here rather than
// taken from the 8-samples-per-symbol modulator, and nothing is resampled:
// the stream is the transmitter as an SDR at sps·6000 samples a second
// hears it.
func modulateHDQPSKAt(dibits []uint8, sps int) []complex64 {
	rrc := filter.RootRaisedCosine(sps, 8, 0.20)
	// Unit-energy taps peak at about 1/sqrt(sps); bring the waveform to a
	// level an SDR would deliver.
	gain := float32(0.3 * math.Sqrt(float64(sps)))
	out := make([]complex64, len(dibits)*sps+len(rrc))
	step := [4]float64{math.Pi / 4, 3 * math.Pi / 4, -math.Pi / 4, -3 * math.Pi / 4}
	theta := 0.0
	for i, d := range dibits {
		theta += step[d&3]
		re, im := gain*float32(math.Cos(theta)), gain*float32(math.Sin(theta))
		seg := out[i*sps : i*sps+len(rrc)]
		for k, h := range rrc {
			seg[k] += complex(h*re, h*im)
		}
	}
	return out
}

// sampledAt returns the 48 kHz stream iq as it would have been sampled at
// rateHz, by windowed-sinc interpolation worked out here (nothing shared
// with the resampler the receiver runs).
func sampledAt(iq []complex64, rateHz float64) []complex64 {
	const a = 12
	step := 48_000 / rateHz
	out := make([]complex64, 0, int(float64(len(iq))/step))
	for n := 0; ; n++ {
		t := float64(n) * step
		k0 := int(math.Floor(t))
		if k0+a >= len(iq) {
			return out
		}
		var re, im float64
		for k := max(k0-a+1, 0); k <= k0+a; k++ {
			d := t - float64(k)
			w := 1.0
			if d != 0 {
				w = math.Sin(math.Pi*d) / (math.Pi * d) * math.Sin(math.Pi*d/a) / (math.Pi * d / a)
			}
			re += w * float64(real(iq[k]))
			im += w * float64(imag(iq[k]))
		}
		out = append(out, complex(float32(re), float32(im)))
	}
}

// runP25P2GrantFrom drives one Phase 2 grant through the composer on a voice
// source that delivers iq at the rate src reports (sdrRate when it reports
// none), in chunks of chunk samples, and returns the recorded raw frames
// once at least minFrames arrive (or the wait expires).
func runP25P2GrantFrom(t *testing.T, src *fakeSource, sdrRate uint32, iq []complex64, chunk, minFrames int) [][]byte {
	t.Helper()
	src.chBuf = len(iq)/chunk + 2
	bus := events.NewBus(8)
	sink := &recordingSink{}
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"VOICE-1": src}},
		Sink:          sink,
		Engine:        &fakeEngine{},
		IQSampleRate:  sdrRate,
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	defer c.Close()
	defer bus.Close()
	bus.Publish(events.Event{
		Kind: events.KindCallStart,
		Payload: trunking.CallStart{
			Grant: trunking.Grant{
				System: "P25P2Site", Protocol: "p25-phase2",
				GroupID: 42, FrequencyHz: 771_506_250, Timeslot: 1,
				P25Phase2Decode: trunking.P25Phase2Decode{Seed: p25p2TestSeed},
			},
			DeviceSerial: "VOICE-1",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	for i := 0; i < len(iq); i += chunk {
		src.SendIQ(iq[i:min(i+chunk, len(iq))])
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && len(sink.rawFrames("VOICE-1")) < minFrames {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	return sink.rawFrames("VOICE-1")
}

// TestComposerP25Phase2DecodesOnA3MSpsVoiceSDR is the issue #1438 regression
// through the production voice chain. A dedicated voice SDR's front end
// divides the SDR rate by a whole number: 3 MS/s (an Airspy Mini) by 62,
// which is 48387 Hz, 8.065 samples per symbol. The Phase 2 receiver built
// its timing loop for 8 and slipped continuously, so every Phase 2 call on
// such an SDR recorded nothing while the control channel stayed locked. Only
// rates 48 kHz divides (2.4, 6 MS/s) decoded. The call here is modulated
// directly at 3 MS/s, 500 samples per symbol.
func TestComposerP25Phase2DecodesOnA3MSpsVoiceSDR(t *testing.T) {
	const superframes = 5
	dibits, want := buildP25P2VoiceStream(superframes)
	iq := modulateHDQPSKAt(dibits, 500)
	min := len(want) - p25p2FramesPerSuperframe
	got := runP25P2GrantFrom(t, newFakeSource(), 3_000_000, iq, 65_536, min)
	n := bestAlignmentMatches(got, want)
	t.Logf("3 MS/s voice SDR: recovered %d of %d voice frames", n, len(want))
	if n < min {
		t.Errorf("3 MS/s voice SDR: recovered %d of %d voice frames, want >= %d", n, len(want), min)
	}
}

// TestComposerP25Phase2DecodesAnOffRateWidebandTap: a wideband voice tap
// whose resampling ratio had to be approximated hands the chain a stream a
// fraction of a percent off 48 kHz and reports the exact rate (#550: 7/57 of
// a 6.25 MS/s polyphase bin is 47971.5 Hz, 594 ppm low). The receiver built
// its timing loop for 8 samples per symbol whatever rate it was given, and
// the loop holds about 40 ppm, so it slipped a symbol every second or so
// and lost a part of every call. Past 200 ppm the receiver now resamples;
// under it (the second case) the loop takes the exact period.
func TestComposerP25Phase2DecodesAnOffRateWidebandTap(t *testing.T) {
	const superframes = 12
	dibits, want := buildP25P2VoiceStream(superframes)
	clean := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	min := len(want) - p25p2FramesPerSuperframe
	for _, tapHz := range []float64{390_625.0 * 7 / 57, 48_000 * (1 + 150e-6)} {
		src := newFakeSource()
		src.baseHz, src.exactHz = uint32(math.Round(tapHz)), tapHz
		got := runP25P2GrantFrom(t, src, 2_400_000, sampledAt(clean, tapHz), 655, min)
		n := bestAlignmentMatches(got, want)
		t.Logf("wideband tap at %.1f Hz: recovered %d of %d voice frames in one run", tapHz, n, len(want))
		if n < min {
			t.Errorf("wideband tap at %.1f Hz: recovered %d of %d voice frames in one run, want >= %d",
				tapHz, n, len(want), min)
		}
	}
}
