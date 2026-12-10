package composer

import (
	"context"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// buildTETRASpeechStream lays out nSlots Normal Continuous Downlink Bursts in
// consecutive 255-dibit timeslots, each a real TCH/S burst: two random
// 137-bit speech frames, channel-coded (tetra.EncodeTCHS), in the two data
// blocks either side of the normal training sequence (BKN1 at [L-115, L-7),
// BKN2 at [L+19, L+127) around the sequence's lead L, the extractor's
// geometry). Everything else is random dibits, as a busy downlink is. The
// frames are not scrambled: a grant with colour code 0 descrambles nothing.
// It returns the dibits and the speech frames a clean decode recovers, in
// order.
func buildTETRASpeechStream(nSlots int, seed int64) (dibits []uint8, want [][]byte) {
	const (
		slot   = 255
		leadIn = 6 * slot // receiver AFC / timing / equalizer warm-up
		ntsAt  = 122      // dibit offset of the training sequence in its slot
		block  = 108      // dibits per data block
	)
	rng := rand.New(rand.NewSource(seed))
	nts := tetra.NormalSyncDibits()
	dibits = make([]uint8, leadIn+(nSlots+1)*slot)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	speech := func() []byte {
		f := make([]byte, 137)
		for i := range f {
			f[i] = uint8(rng.Intn(2))
		}
		return f
	}
	for s := 0; s < nSlots; s++ {
		frame := tetra.EncodeTCHS(speech(), speech())
		d := tetra.TetraBitsToDibits(framing.UnpackBitsMSB(frame, tetra.TrafficFrameBytes*8))
		L := leadIn + s*slot + ntsAt
		copy(dibits[L:], nts)
		copy(dibits[L-115:], d[:block])
		copy(dibits[L+19:], d[block:])
		want = append(want, tetra.TCHSpeechFrames(frame)...)
	}
	return dibits, want
}

// withChannelNoise adds white noise 20 dB under iq's mean power. The TETRA
// receiver's blind equalizer needs a floor to work against; a noise-free
// constant-modulus input is a degenerate case for it.
func withChannelNoise(iq []complex64, seed int64) []complex64 {
	var p float64
	for _, s := range iq {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	sigma := math.Sqrt(p / float64(len(iq)) / 100 / 2)
	rng := rand.New(rand.NewSource(seed))
	out := make([]complex64, len(iq))
	for i, s := range iq {
		out[i] = s + complex(float32(rng.NormFloat64()*sigma), float32(rng.NormFloat64()*sigma))
	}
	return out
}

// runTETRAGrantFrom drives one TETRA grant through the composer's solo voice
// chain on a source that delivers iq at the rate src reports (sdrRate when
// it reports none), in chunks of chunk samples, and returns the recorded
// speech frames once at least minFrames arrive (or the wait expires).
func runTETRAGrantFrom(t *testing.T, src *fakeSource, sdrRate uint32, iq []complex64, chunk, minFrames int) [][]byte {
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
		// The no-voice window is twice the hangtime, on the wall clock; the
		// receiver has to reach the first speech burst inside it on a loaded
		// -race runner (the lifecycle test's reason for the same value).
		VoiceHangtime: 2 * time.Second,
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
				System: "TETRASite", Protocol: "tetra",
				GroupID: 1234, FrequencyHz: 390_000_000, Timeslot: 1,
			},
			DeviceSerial: "VOICE-1",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 10*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	for i := 0; i < len(iq); i += chunk {
		src.SendIQ(iq[i:min(i+chunk, len(iq))])
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && len(sink.rawFrames("VOICE-1")) < minFrames {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	return sink.rawFrames("VOICE-1")
}

// TestComposerTETRADecodesOffTheControlChannelsRate is the issue #1438
// defect on the TETRA voice path. The TETRA receiver rounded its stream's
// samples per symbol to a whole number and built its timing loop for that,
// and only the control-channel paths hand it 144 kHz (8 exactly):
//
//   - a dedicated voice SDR's front end divides the SDR rate by a whole
//     number, and no common SDR rate is a multiple of 144 kHz: 2.4 MS/s (an
//     RTL-SDR) and 3 MS/s (an Airspy Mini) both give 150 kHz, 8.33 samples
//     per symbol;
//   - a wideband voice tap streams 48 kHz whatever the protocol, 2.67
//     samples per symbol.
//
// Either way the call was granted and followed, and recorded nothing: every
// burst failed its CRC. The stream here is a run of real TCH/S bursts,
// modulated at 144 kHz and resampled to the source's rate by interpolation
// that shares nothing with the receiver's resampler.
func TestComposerTETRADecodesOffTheControlChannelsRate(t *testing.T) {
	const slots = 40
	dibits, want := buildTETRASpeechStream(slots, 1438)
	clean := demod.ModulatePiOver4DQPSK(dibits, 8, 8, 0.35, math.Pi/4)
	// The first bursts can fall inside the receiver's acquisition.
	min := len(want) * 8 / 10

	cases := []struct {
		name    string
		rateHz  float64 // what the source streams
		sdrRate uint32  // the composer's configured voice rate
		tap     bool    // the source reports its own (exact) rate
		chunk   int
	}{
		{"2.4 MS/s voice SDR", 2_400_000, 2_400_000, false, 65_536},
		{"48 kHz wideband voice tap", 48_000, 2_400_000, true, 1_311},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			iq := withChannelNoise(demod.SampledAt(clean, 144_000, tc.rateHz), 7)
			src := newFakeSource()
			if tc.tap {
				src.baseHz, src.exactHz = uint32(tc.rateHz), tc.rateHz
			}
			got := runTETRAGrantFrom(t, src, tc.sdrRate, iq, tc.chunk, min)
			n := bestAlignmentMatches(got, want)
			t.Logf("%s: recovered %d of %d speech frames", tc.name, n, len(want))
			if n < min {
				t.Errorf("%s: recovered %d of %d speech frames, want >= %d", tc.name, n, len(want), min)
			}
		})
	}
}
