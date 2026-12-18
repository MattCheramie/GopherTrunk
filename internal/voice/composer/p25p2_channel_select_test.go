package composer

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
)

// TestComposerP25Phase2DedicatedSDRRejectsAdjacentChannel is the issue #1438
// regression for the Phase 2 voice chain on a dedicated SDR (2.4 MS/s, the
// decimating front end). That front end's filter is designed at the input
// rate, so it is about −3 dB at 25 kHz and passes everything in its ±24 kHz
// output: a P25 channel 12.5 kHz away reached the receiver at full strength,
// pulled the coarse carrier seed onto itself or the ±6 kHz clamp, and the
// call recorded none of its own frames. (The wideband-tap path, already at
// 48 kHz, channel-selects in the front end: see
// TestComposerP25Phase2VoiceChainSurvivesAdjacentChannel.) The receiver now
// selects ±6.25 kHz around the seeded carrier on this path, so the call
// records its frames with the neighbor present, also when the tuner put the
// carrier 3.3 kHz off.
func TestComposerP25Phase2DedicatedSDRRejectsAdjacentChannel(t *testing.T) {
	const (
		iqRate      = 2_400_000.0
		superframes = 8
	)
	dibitsW, wantW := buildP25P2VoiceStreamSeed(superframes, 0)
	dibitsN, _ := buildP25P2VoiceStreamSeed(superframes, 500_000)
	w48 := demod.ModulateHDQPSKSpec(dibitsW, 8, 8, 0.20)
	n48 := demod.ModulateHDQPSKSpec(dibitsN, 8, 8, 0.20)
	for _, tc := range []struct {
		carrierHz, neighborHz, neighborDB float64
	}{
		{0, 12_500, 0},
		{0, -12_500, 10},
		{3300, 12_500, 0},
	} {
		t.Run(fmt.Sprintf("carrier%+.0f_neighbor%+.0f_%+.0fdB", tc.carrierHz, tc.neighborHz, tc.neighborDB), func(t *testing.T) {
			g := math.Pow(10, tc.neighborDB/20)
			rng := rand.New(rand.NewSource(1438))
			x := make([]complex64, len(w48))
			for i := range x {
				x[i] = w48[i]*phasor(tc.carrierHz, i) +
					complex(float32(g), 0)*n48[min(i, len(n48)-1)]*phasor(tc.carrierHz+tc.neighborHz, i) +
					complex(float32(0.01*rng.NormFloat64()), float32(0.01*rng.NormFloat64()))
			}
			iq := dsp.NewResampler(50, 1, 16, 8.6).Process(nil, x)
			got := runP25P2GrantIQAt(t, iq, iqRate, 1, p25p2FramesPerSuperframe*(superframes-2))
			if m := bestAlignmentMatches(got, wantW); m < p25p2FramesPerSuperframe {
				t.Errorf("the call recorded %d of its own frames (%d recorded in all) with a neighbor at %+.0f Hz, %+.0f dB; want >= %d",
					m, len(got), tc.neighborHz, tc.neighborDB, p25p2FramesPerSuperframe)
			}
		})
	}
}

// phasor is e^{j2π·hz·i/48000}.
func phasor(hz float64, i int) complex64 {
	s, c := math.Sincos(2 * math.Pi * hz * float64(i) / 48_000)
	return complex(float32(c), float32(s))
}

// The receiver select is on only where the front end decimates: the
// wideband-tap path (already 48 kHz) keeps its front-end select and an
// unchanged receiver.
func TestP25P2VoiceChannelSelectOnlyWhenDecimating(t *testing.T) {
	for _, tc := range []struct {
		iqHz float64
		want float64
	}{
		{48_000, 0},
		{2_400_000, p25p2ChannelSelectHz},
		{2_048_000, p25p2ChannelSelectHz},
		{10_000_000, p25p2ChannelSelectHz},
	} {
		if got := p25p2VoiceChannelSelectHz(newP25P2VoiceFrontEnd(tc.iqHz, 12_500)); got != tc.want {
			t.Errorf("input %.0f Hz: receiver select %.0f Hz, want %.0f", tc.iqHz, got, tc.want)
		}
	}
}
