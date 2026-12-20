package composer

import (
	"context"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	p25p1rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// p25p1QualityCall runs one P25 Phase 1 voice call through the composer the way
// the air delivers it, leadSamples of the empty channel before the key-up and
// tailSamples after the unkey (no terminator), and returns the EVM (%) and SNR
// (dB) the call ended with. The channel's noise is under the transmission too.
// The whole stream reaches the chain as one chunk, as a replay's can.
func p25p1QualityCall(t *testing.T, mode string, ldus int, leadSamples, tailSamples int) (evm, snr float64, ok bool) {
	t.Helper()
	const (
		sampleRate = 48_000.0
		noiseAmp   = 0.005
		signalAmp  = 0.3
	)
	dibits, _ := buildP25P1VoiceStream(t, ldus)
	var tx []complex64
	if mode == "cqpsk" {
		tx = dibitsToLSMIQTest(dibits, 10, p25p1rx.PulseSpanSymbols, p25p1rx.RolloffAlpha)
	} else {
		tx = demod.ModulateP25C4FM(dibits, sampleRate, 1800)
	}
	rnd := rand.New(rand.NewSource(878))
	noise := func() complex64 {
		return complex(float32(rnd.NormFloat64()*noiseAmp), float32(rnd.NormFloat64()*noiseAmp))
	}
	iq := make([]complex64, 0, leadSamples+len(tx)+tailSamples)
	for i := 0; i < leadSamples; i++ {
		iq = append(iq, noise())
	}
	for _, s := range tx {
		iq = append(iq, complex(real(s)*signalAmp, imag(s)*signalAmp)+noise())
	}
	for i := 0; i < tailSamples; i++ {
		iq = append(iq, noise())
	}

	src := newFakeSource()
	bus := events.NewBus(8)
	eng := &fakeEngine{}
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"VOICE-1": src}},
		Sink:          &recordingSink{},
		Engine:        eng,
		IQSampleRate:  uint32(sampleRate),
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
		// Long enough that a slow machine cannot end the call between two
		// LDUs (or before the first, the no-voice window being twice this).
		VoiceHangtime: time.Second,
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
				System: "P25", Protocol: "p25", GroupID: 42, FrequencyHz: 851_000_000,
				P25Phase1DemodMode: mode,
			},
			DeviceSerial: "VOICE-1",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	src.SendIQ(iq)
	waitFor(t, 15*time.Second, func() bool { return eng.endedCount() > 0 })
	m, ok := eng.demod("VOICE-1")
	return m[0], m[1], ok
}

// TestComposerP25Phase1CallQualityLeavesOutTheEmptyChannel: the per-call EVM
// and SNR (the History page's figures, compared against SDRTrunk's, #878) were
// measured on the call's first 8448 symbols, whatever they were. A voice chain
// starts at the grant, before the transmitter keys up, and outlives it by the
// hangtime, so a call granted a second before its key-up was measured mostly on
// the empty channel, and a short one on the noise after its unkey. Measured on
// the old tracker: CQPSK 71 % / 99 dB with a 1 s lead against 14 % / 24.5 dB
// without (99 dB being the M2M4 estimator's reading of noise), 46 % / 4.2 dB
// for a short call with 1 s after it against 19 % / 23.7 dB; C4FM 20.5 %
// against 14.3 %, and 27.8 % against 15.7 %. The window now keeps only the
// symbols between two decoded voice frames, so neither moves the figure.
func TestComposerP25Phase1CallQualityLeavesOutTheEmptyChannel(t *testing.T) {
	const second = 48_000
	for _, mode := range []string{"cqpsk", "c4fm"} {
		for _, tc := range []struct {
			name       string
			ldus       int
			lead, tail int
		}{
			{"keyed up 1 s after the grant", 12, second, 0},
			{"a short call, then 1 s of the empty channel", 4, 0, second},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				refEVM, refSNR, ok := p25p1QualityCall(t, mode, tc.ldus, 0, 0)
				if !ok {
					t.Fatal("the call with no empty channel around it was not measured")
				}
				evm, snr, ok := p25p1QualityCall(t, mode, tc.ldus, tc.lead, tc.tail)
				if !ok {
					t.Fatal("the call was not measured")
				}
				t.Logf("EVM %.2f %% / SNR %.2f dB; with no empty channel around the call %.2f %% / %.2f dB",
					evm, snr, refEVM, refSNR)
				if math.Abs(evm-refEVM) > 2 || math.Abs(snr-refSNR) > 1.5 {
					t.Errorf("EVM %.2f %% / SNR %.2f dB, want within 2 points / 1.5 dB of the call's own %.2f %% / %.2f dB",
						evm, snr, refEVM, refSNR)
				}
			})
		}
	}
}
