package wbvoice

import (
	"context"
	"io"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// tapCarrierHz runs a steady carrier at carrierOffsetHz from the wideband
// centre through the tap and returns where it sits in the tap's output, in
// Hz from the middle of the tap, measured on the settled half.
func tapCarrierHz(t *testing.T, v *VirtualTuner, fake *fakeDevice, broker *iqtap.Broker, sdrRate, carrierOffsetHz float64) float64 {
	t.Helper()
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
	iqCh, err := v.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}

	const chunkN, numChunks, wantSamples = 4096, 60, 3000
	go func() {
		step := 2 * math.Pi * carrierOffsetHz / sdrRate
		phase := 0.0
		for i := 0; i < numChunks; i++ {
			chunk := make([]complex64, chunkN)
			for j := range chunk {
				chunk[j] = complex64(complex(math.Cos(phase), math.Sin(phase)))
				phase += step
			}
			select {
			case fake.stream <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()

	var all []complex64
	deadline := time.After(20 * time.Second)
	for len(all) < wantSamples {
		select {
		case out, ok := <-iqCh:
			if !ok {
				t.Fatalf("tap stream ended after %d samples, want %d", len(all), wantSamples)
			}
			all = append(all, out...)
		case <-deadline:
			t.Fatalf("collected only %d output samples, want %d", len(all), wantSamples)
		}
	}
	settled := all[len(all)/2:]
	var re, im float64
	for i := 1; i < len(settled); i++ {
		a, b := complex128(settled[i]), complex128(settled[i-1])
		p := a * complex(real(b), -imag(b))
		re += real(p)
		im += imag(p)
	}
	return math.Atan2(im, re) * v.SampleRateExactHz() / (2 * math.Pi)
}

// An SDR whose reference is off receives every carrier off frequency by its
// own frequency times the error. The reporter's Airspy Mini (issue #1438) sat
// +4.4 ppm off, and one a little worse puts a 770 MHz channel past where the
// P25 Phase 2 voice chain finds a carrier at all. A tap told the SDR's error
// sits where the SDR receives the channel, so the chain is handed a centred
// carrier; without it the carrier arrives the whole error away.
func TestClockCorrectionCentresACarrierTheSDRReceivesOffFrequency(t *testing.T) {
	const (
		sdrRate    = 2_400_000.0
		widebandHz = 770_000_000
		targetHz   = 770_506_250
		clockPPM   = 6.5 // +5008 Hz at the target
	)
	receivedAt := float64(targetHz-widebandHz) + float64(targetHz)*clockPPM*1e-6

	for _, tc := range []struct {
		name    string
		ppm     func() (float64, bool)
		wantHz  float64
		wantCor float64
	}{
		{"no clock error established", nil, 5008, 0},
		{"clock error established", func() (float64, bool) { return clockPPM, true }, 0, 5008},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeDevice()
			broker := iqtap.New(fake, 64, slog.New(slog.NewTextHandler(io.Discard, nil)))
			v, err := New(Options{
				Serial: "tap-0", Broker: broker,
				WidebandCenterHz: widebandHz, SDRSampleRateHz: sdrRate,
				ClockErrorPPM: tc.ppm,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := v.SetCenterFreq(targetHz); err != nil {
				t.Fatal(err)
			}
			g := v.TapGeometry()
			if g.OffsetHz != targetHz-widebandHz {
				t.Errorf("geometry offset = %v, want the nominal %d", g.OffsetHz, targetHz-widebandHz)
			}
			if g.ClockCorrectionHz != tc.wantCor {
				t.Errorf("geometry clock correction = %v Hz, want %v", g.ClockCorrectionHz, tc.wantCor)
			}
			got := tapCarrierHz(t, v, fake, broker, sdrRate, receivedAt)
			if math.Abs(got-tc.wantHz) > 5 {
				t.Errorf("carrier the SDR receives %.0f ppm high arrives %+.1f Hz from the middle of the tap, want %+.0f",
					clockPPM, got, tc.wantHz)
			}
		})
	}
}

// The correction is taken when the call is bound, so the stream and the
// geometry the call's record carries describe the same tap even when the
// estimate moves before the stream opens.
func TestClockCorrectionIsFixedAtSetCenterFreq(t *testing.T) {
	const sdrRate, widebandHz, targetHz = 2_400_000.0, 450_000_000, 450_300_000
	ppm := 10.0
	fake := newFakeDevice()
	broker := iqtap.New(fake, 64, slog.New(slog.NewTextHandler(io.Discard, nil)))
	v, err := New(Options{
		Serial: "tap-0", Broker: broker,
		WidebandCenterHz: widebandHz, SDRSampleRateHz: sdrRate,
		ClockErrorPPM: func() (float64, bool) { return ppm, true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.SetCenterFreq(targetHz); err != nil {
		t.Fatal(err)
	}
	ppm = -10 // the estimate moves after the bind
	g := v.TapGeometry()
	if g.ClockCorrectionHz != 4503 || g.ClockPPM != 10 {
		t.Fatalf("geometry = %+v, want the +4503 Hz / 10 ppm taken at SetCenterFreq", g)
	}
	// A carrier received where the bind-time estimate put it arrives centred.
	got := tapCarrierHz(t, v, fake, broker, sdrRate, float64(targetHz-widebandHz)+4503)
	if math.Abs(got) > 5 {
		t.Errorf("carrier arrives %+.1f Hz from the middle of the tap, want 0: the stream must use the correction the bind took", got)
	}
	// The next bind takes the new estimate.
	if err := v.SetCenterFreq(targetHz); err != nil {
		t.Fatal(err)
	}
	if g := v.TapGeometry(); g.ClockCorrectionHz != -4503 || g.ClockPPM != -10 {
		t.Errorf("geometry after a second bind = %+v, want -4503 Hz / -10 ppm", g)
	}
}

func TestClockCorrectionIgnoresWhatIsNotAClockError(t *testing.T) {
	const sdrRate, widebandHz = 2_400_000, 851_500_000
	edge := uint32(widebandHz + sdrRate*(0.5-GuardFrac)) // the last frequency CanTune accepts
	for _, tc := range []struct {
		name   string
		ppm    float64
		ok     bool
		target uint32
	}{
		{"none established", 6.5, false, 852_000_000},
		{"not a number", math.NaN(), true, 852_000_000},
		{"far past any crystal", 400, true, 852_000_000},
		{"too small to move the tap a hertz", 0.0001, true, 852_000_000},
		{"would push the tap out of the usable window", 6.5, true, edge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := iqtap.New(newFakeDevice(), 0, slog.New(slog.NewTextHandler(io.Discard, nil)))
			v, err := New(Options{
				Serial: "tap-0", Broker: broker,
				WidebandCenterHz: widebandHz, SDRSampleRateHz: sdrRate,
				ClockErrorPPM: func() (float64, bool) { return tc.ppm, tc.ok },
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := v.SetCenterFreq(tc.target); err != nil {
				t.Fatalf("SetCenterFreq(%d) = %v", tc.target, err)
			}
			if g := v.TapGeometry(); g.ClockCorrectionHz != 0 || g.ClockPPM != 0 {
				t.Errorf("geometry = %+v, want no clock correction", g)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if _, err := v.StreamIQ(ctx); err != nil {
				t.Errorf("StreamIQ = %v, want the uncorrected tap to open", err)
			}
		})
	}
}
