package composer

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/wbvoice"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// widebandFake is the wideband SDR under a wbvoice tap: it hands the broker
// whatever the test pushes into stream.
type widebandFake struct {
	serial string
	stream chan []complex64
}

func (f *widebandFake) Info() sdr.Info             { return sdr.Info{Driver: "fake", Serial: f.serial} }
func (f *widebandFake) SetCenterFreq(uint32) error { return nil }
func (f *widebandFake) SetSampleRate(uint32) error { return nil }
func (f *widebandFake) SetGain(int) error          { return nil }
func (f *widebandFake) SetPPM(int) error           { return nil }
func (f *widebandFake) SetBiasTee(bool) error      { return nil }
func (f *widebandFake) Close() error               { return nil }
func (f *widebandFake) StreamIQ(context.Context) (<-chan []complex64, error) {
	return f.stream, nil
}

// clockTapCall is one Phase 2 call followed on a wideband voice tap.
type clockTapCall struct {
	frames [][]byte
	record VoiceDiagRecord
	logs   string
}

// runP25P2CallOnWidebandTap follows one P25 Phase 2 grant on a real
// wbvoice.VirtualTuner over wideband IQ (the path a `role: wideband` SDR's
// voice taps take), through the production voice chain, and returns what was
// recorded and the call's diagnostic record. clockPPM is what the tap is
// told the SDR's clock error is; nil is a tap with no clock correction.
func runP25P2CallOnWidebandTap(t *testing.T, wideband []complex64, sdrRate, widebandHz, grantHz uint32, clockPPM func() (float64, bool)) clockTapCall {
	t.Helper()
	const chunk = 16384
	dev := &widebandFake{serial: "AIRSPY-1", stream: make(chan []complex64)}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	// A subscriber queue deeper than the whole stream: the test pushes IQ
	// as fast as the chain takes it, and nothing may be shed on the way.
	broker := iqtap.New(dev, len(wideband)/chunk+8, quiet)
	tap, err := wbvoice.New(wbvoice.Options{
		Serial: "wb:AIRSPY-1:tap-0", Broker: broker,
		WidebandCenterHz: widebandHz, SDRSampleRateHz: sdrRate,
		ClockErrorPPM: clockPPM, Log: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The voice pool binds the grant's frequency before the chain starts.
	if err := tap.SetCenterFreq(grantHz); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	primary, err := broker.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range primary {
		}
	}()

	bus := events.NewBus(8)
	g := p25p2DiagGrant()
	g.FrequencyHz = grantHz
	eng := &endingEngine{bus: bus, grant: g}
	sink := &recordingSink{}
	c, logs, stop := diagComposer(t, tap, eng, bus, 1500*time.Millisecond, wbvoice.NarrowbandRateHz, func(o *Options) {
		o.Sink = sink
	})
	defer stop()

	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	for i := 0; i < len(wideband); i += chunk {
		select {
		case dev.stream <- wideband[i:min(i+chunk, len(wideband))]:
		case <-time.After(20 * time.Second):
			t.Fatal("the wideband stream stopped being read")
		}
	}
	var rec VoiceDiagRecord
	waitFor(t, 30*time.Second, func() bool {
		var ok bool
		rec, ok = c.VoiceDiagnostic(g.CallID)
		return ok
	})
	return clockTapCall{frames: sink.rawFrames("VOICE-1"), record: rec, logs: logs.String()}
}

// TestComposerP25Phase2FollowsTheSDRsClockOnAWidebandTap is issue #1438 on
// the path the reporter runs: one wideband SDR carrying the control channel
// and the voice taps. An SDR whose reference is off receives every channel
// off frequency by the channel's frequency times the error, and the Phase 2
// voice chain finds a carrier only to about 3.4 kHz: 4.4 ppm at 770 MHz,
// where the reporter's Airspy Mini sat, and past that it records nothing
// while the control channel on the same SDR decodes as if nothing were wrong.
//
// Told the error the control channel established, the tap sits where the SDR
// receives the channel and the chain is handed a centred carrier. The call's
// record still reads the SDR's whole error (the offset from the grant
// frequency as received), with the tap's share beside it.
//
// Both arms run each case: the same wideband IQ decodes with the correction
// and does not without it. The second arm is what makes the first one mean
// anything, so it is asserted too; a receiver that one day reaches these
// offsets by itself needs this fixture moved further out, not the assertion
// dropped.
func TestComposerP25Phase2FollowsTheSDRsClockOnAWidebandTap(t *testing.T) {
	const (
		sdrRate     = 240_000 // 40 samples per symbol, a small wideband stream
		widebandHz  = 770_400_000
		grantHz     = 770_456_250
		superframes = 8
	)
	dibits, want := buildP25P2AirVoiceStream(superframes, [2]int{0, 900_000})
	clean := demod.ModulateHDQPSKSpec(dibits, sdrRate/6000, 8, 0.20)
	min := len(want[0]) - p25p2FramesPerSuperframe

	for _, clockPPM := range []float64{6.5, -12} {
		// Where this SDR receives the grant's carrier: the tap's nominal
		// offset plus the channel's frequency times the clock error. One
		// reference sets the sample clock too, so the symbols arrive off
		// rate by the same ppm. Noise 10 dB under the carrier across the
		// whole stream is about 23 dB carrier-to-noise in the channel.
		errHz := math.Round(float64(grantHz) * clockPPM * 1e-6)
		wideband := keyUpIQ(demod.OffRate(clean, clockPPM), sdrRate, 300, float64(grantHz-widebandHz)+errHz, 10)

		t.Run(fmt.Sprintf("%+.1fppm/tap follows", clockPPM), func(t *testing.T) {
			got := runP25P2CallOnWidebandTap(t, wideband, sdrRate, widebandHz, grantHz,
				func() (float64, bool) { return clockPPM, true })
			n := bestAlignmentMatches(got.frames, want[0])
			t.Logf("SDR %+.1f ppm off (carrier %+.0f Hz at %.5f MHz), tap told: recovered %d of %d frames",
				clockPPM, errHz, float64(grantHz)/1e6, n, len(want[0]))
			if n < min {
				t.Fatalf("recovered %d of %d frames, want >= %d", n, len(want[0]), min)
			}
			sd := got.record.SDR
			if sd.CarrierTapHz == nil || *sd.CarrierTapHz != errHz {
				t.Errorf("carrier_tap_hz = %v, want %.0f", sd.CarrierTapHz, errHz)
			}
			// The chain measured what was left (next to nothing); the
			// record adds the tap's share back, so the offset is still the
			// SDR's whole error and the clock warning still sees it.
			if sd.CarrierOffsetHz == nil || math.Abs(*sd.CarrierOffsetHz-errHz) > 150 {
				t.Errorf("carrier_offset_hz = %v, want the SDR's whole error %.0f ± 150", sd.CarrierOffsetHz, errHz)
			}
			if sd.CarrierOffsetPPM == nil || math.Abs(*sd.CarrierOffsetPPM-clockPPM) > 0.25 {
				t.Errorf("carrier_offset_ppm = %v, want %.1f ± 0.25", sd.CarrierOffsetPPM, clockPPM)
			}
			if d := got.record.Tap.DDC; d == nil || d.ClockCorrectionHz != errHz || d.ClockPPM != clockPPM || d.OffsetHz != grantHz-widebandHz {
				t.Errorf("tap geometry = %+v, want the nominal offset %d with clock correction %.0f Hz (%.1f ppm)",
					d, grantHz-widebandHz, errHz, clockPPM)
			}
			if want := fmt.Sprintf("sdr.carrier_tap_hz=%.0f", errHz); !strings.Contains(got.logs, want) {
				t.Errorf("the diagnostics line lacks %q:\n%s", want, got.logs)
			}
		})

		t.Run(fmt.Sprintf("%+.1fppm/tap on the nominal frequency", clockPPM), func(t *testing.T) {
			got := runP25P2CallOnWidebandTap(t, wideband, sdrRate, widebandHz, grantHz, nil)
			n := bestAlignmentMatches(got.frames, want[0])
			t.Logf("SDR %+.1f ppm off (carrier %+.0f Hz), tap on the nominal frequency: recovered %d of %d frames",
				clockPPM, errHz, n, len(want[0]))
			if n >= min {
				t.Fatalf("the chain decoded %d of %d frames with the carrier %+.0f Hz off and no correction: "+
					"this fixture no longer shows what the correction is for; move it further out", n, len(want[0]), errHz)
			}
			if got.record.SDR.CarrierTapHz != nil {
				t.Errorf("carrier_tap_hz = %v on a tap that was not moved", *got.record.SDR.CarrierTapHz)
			}
		})
	}
}

// TestClockWarningSaysTheTapsFollow: the clock warning's remedy stands when
// the taps are already following the error (nothing else the SDR feeds is
// corrected), but the operator reading it should know why calls decode
// anyway.
func TestClockWarningSaysTheTapsFollow(t *testing.T) {
	const cc = 770_106_250
	sym := &ControlSymbolTiming{PPM: 4.4, SpanSeconds: 30, ErrPPM: 0.3}
	for _, following := range []bool{false, true} {
		corr := NewClockCorrection(slog.New(slog.NewTextHandler(io.Discard, nil)))
		if following {
			corr.NoteControl("AIRSPY-1", cc, 3400, sym, time.Now())
		}
		bus := events.NewBus(8)
		c, logs, stop := diagComposer(t, newFakeSource(), &fakeEngine{}, bus, time.Second, 48_000, func(o *Options) {
			o.SDRDriver = func(string) string { return "airspy" }
			o.SDRPPM = func(string) (int, bool) { return 0, true }
			o.ClockCorrection = corr
		})
		c.NoteControlCarrier("AIRSPY-1", cc, 3400, sym)
		out := logs.String()
		stop()
		if !strings.Contains(out, "this SDR's clock looks off") || !strings.Contains(out, "airspy_calibrate") {
			t.Fatalf("following=%v: want the clock warning with its remedy, got:\n%s", following, out)
		}
		said := strings.Contains(out, "taps_follow_ppm=4.4") && strings.Contains(out, "sdr.clock_correction")
		if said != following {
			t.Errorf("following=%v: the warning says the taps follow = %v:\n%s", following, said, out)
		}
	}
}
