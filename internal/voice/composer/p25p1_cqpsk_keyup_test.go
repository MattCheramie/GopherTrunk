package composer

import (
	"context"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
	p25p1rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestBoundaryDemodMetricsIgnoreNonFinitePoints: the per-call EVM came out as
// +Inf whenever one buffered constellation point was NaN (the estimator's
// nearest-point search starts at +Inf and a NaN distance never replaces it).
// That value went into the call log and emptied the History response (issue
// #1492). A point that is not finite is not a measurement, and a call with
// nothing else to measure reports no metric at all.
func TestBoundaryDemodMetricsIgnoreNonFinitePoints(t *testing.T) {
	nan := float32(math.NaN())
	inf := float32(math.Inf(1))

	t.Run("constellation", func(t *testing.T) {
		c, _, _ := mkBoundaryComposer(t, false, 150*time.Millisecond)
		bt := c.newBoundaryTracker("VOICE-1", 0, nil)
		// A clean π/4-DQPSK ring with non-finite points scattered through it.
		pts := make([]complex64, 0, demodWarmupSkip+2048)
		for i := 0; i < demodWarmupSkip+2048; i++ {
			a := float64(i%8) * math.Pi / 4
			p := complex(float32(math.Cos(a)), float32(math.Sin(a)))
			switch i % 97 {
			case 5:
				p = complex(nan, nan)
			case 41:
				p = complex(inf, 0)
			}
			pts = append(pts, p)
		}
		bt.onVoice(0)
		bt.observeSymbols(pts)
		bt.onVoice(0)
		evm, snr, ok := bt.demodMetrics()
		if !ok {
			t.Fatal("demodMetrics reported no measurement for a clean ring with a few bad points")
		}
		if math.IsNaN(evm) || math.IsInf(evm, 0) || math.IsNaN(snr) || math.IsInf(snr, 0) {
			t.Fatalf("EVM = %v, SNR = %v, want finite", evm, snr)
		}
		if evm > 5 {
			t.Errorf("EVM = %v%%, want ~0: the finite points are a clean ring", evm)
		}
	})

	t.Run("constellation with nothing finite", func(t *testing.T) {
		c, _, _ := mkBoundaryComposer(t, false, 150*time.Millisecond)
		bt := c.newBoundaryTracker("VOICE-1", 0, nil)
		pts := make([]complex64, demodWarmupSkip+2048)
		for i := range pts {
			pts[i] = complex(nan, nan)
		}
		bt.onVoice(0)
		bt.observeSymbols(pts)
		bt.onVoice(0)
		if evm, snr, ok := bt.demodMetrics(); ok {
			t.Errorf("demodMetrics = (%v, %v, true) for all-NaN points, want no measurement", evm, snr)
		}
	})

	t.Run("soft eye", func(t *testing.T) {
		c, _, _ := mkBoundaryComposer(t, false, 150*time.Millisecond)
		bt := c.newBoundaryTracker("VOICE-1", 0, nil)
		rails := []float32{-3, -1, 1, 3}
		soft := make([]float32, demodWarmupSkip+2048)
		for i := range soft {
			soft[i] = rails[i%4]
			if i%89 == 7 {
				soft[i] = nan
			}
		}
		bt.onVoice(0)
		bt.observeSoft(soft)
		bt.onVoice(0)
		evm, snr, ok := bt.demodMetrics()
		if !ok {
			t.Fatal("demodMetrics reported no measurement for a clean eye with a few bad samples")
		}
		if math.IsNaN(evm) || math.IsInf(evm, 0) || math.IsNaN(snr) || math.IsInf(snr, 0) || evm > 5 {
			t.Fatalf("EVM = %v, SNR = %v, want finite and ~0%% EVM", evm, snr)
		}
	})
}

// TestComposerP25Phase1CQPSKCallKeyedUpAfterTheGrant runs a CQPSK voice call
// the way the air delivers one: the chain starts at the grant, hears the empty
// channel, and the transmitter keys up half a second later. The receiver's
// blind equalizer overflowed to NaN on that level step and never came back, so
// the whole call decoded nothing, and the call ended with an infinite EVM for
// its record (issue #1492).
func TestComposerP25Phase1CQPSKCallKeyedUpAfterTheGrant(t *testing.T) {
	const (
		sampleRate = 48_000.0
		sps        = 10
		ldus       = 12
		noiseAmp   = 1e-3
		signalAmp  = 0.3
	)
	framesPerLDU := phase1.LDUVoiceSubframeCount

	dibits, want := buildP25P1VoiceStream(t, ldus)
	tx := dibitsToLSMIQTest(dibits, sps, p25p1rx.PulseSpanSymbols, p25p1rx.RolloffAlpha)
	rnd := rand.New(rand.NewSource(1492))
	noise := func() complex64 {
		return complex(float32(rnd.NormFloat64()*noiseAmp), float32(rnd.NormFloat64()*noiseAmp))
	}
	iq := make([]complex64, 0, 24_000+len(tx))
	for i := 0; i < 24_000; i++ { // half a second of the empty channel
		iq = append(iq, noise())
	}
	for _, s := range tx {
		iq = append(iq, complex(real(s)*signalAmp, imag(s)*signalAmp)+noise())
	}

	src := newFakeSource()
	bus := events.NewBus(8)
	sink := &recordingSink{}
	eng := &fakeEngine{}
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"VOICE-1": src}},
		Sink:          sink,
		Engine:        eng,
		IQSampleRate:  uint32(sampleRate),
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
		VoiceHangtime: 300 * time.Millisecond,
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
				System: "Simulcast-P25", Protocol: "p25",
				GroupID: 42, FrequencyHz: 851_000_000,
				P25Phase1DemodMode: "cqpsk",
			},
			DeviceSerial: "VOICE-1",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	src.SendIQ(iq)

	// Give the chain time to work through the stream; the old receiver never
	// produces a frame, so this cannot be a wait for frames.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && len(sink.rawFrames("VOICE-1")) < (ldus-2)*framesPerLDU {
		time.Sleep(10 * time.Millisecond)
	}
	got := sink.rawFrames("VOICE-1")
	matches := bestAlignmentMatches(got, want)
	t.Logf("decoded %d of the call's %d voice frames", matches, len(want))
	if matches < (ldus-3)*framesPerLDU {
		t.Errorf("decoded %d of the call's %d voice frames (%d captured); want at least %d",
			matches, len(want), len(got), (ldus-3)*framesPerLDU)
	}

	// The call ends on hangtime once the stream runs dry; whatever quality
	// figure it leaves must be a number.
	waitFor(t, 5*time.Second, func() bool { return eng.endedCount() > 0 })
	if m, ok := eng.demod("VOICE-1"); ok {
		if math.IsNaN(m[0]) || math.IsInf(m[0], 0) || math.IsInf(m[1], 0) || m[1] >= demodSNRCapDB {
			t.Errorf("call ended with EVM %v%% / SNR %v dB, want a finite EVM and an SNR under the maximum or none (NaN, #1496)", m[0], m[1])
		}
	}
}
