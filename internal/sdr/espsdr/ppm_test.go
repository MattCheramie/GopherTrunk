package espsdr

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// TestMeasurePPMStream: on an S3 over native USB the crystal error is
// measured on the stream, beside the carrier, to a few hundredths of a ppm,
// whatever correction the board was opened with.
func TestMeasurePPMStream(t *testing.T) {
	for _, configured := range []float64{0, 7, -3.5} {
		b := espsdrtest.NewBoard(t)
		b.PPM, b.Noise = 7.3, 0.02
		b.ToneHz, b.ToneAmp = 2_412_345_678, 0.3
		d := openFake(t, b, Spec{PPM: configured})
		r, err := MeasurePPM(context.Background(), d, PPMOptions{CarrierHz: 2_412_345_678, GainTenth: 300, For: time.Second})
		if err != nil {
			t.Fatalf("configured %g: %v", configured, err)
		}
		if !r.Stream || r.RateHz != 250_000 {
			t.Errorf("configured %g: stream %v at %d S/s, want the 250 kS/s stream", configured, r.Stream, r.RateHz)
		}
		if math.Abs(r.PPM-7.3) > 0.02 {
			t.Errorf("configured %g: measured %.4f ppm, want 7.3 (carrier at %.2f Hz, expected %.2f)", configured, r.PPM, r.MeasuredHz, r.ExpectedHz)
		}
		if r.Uncertainty <= 0 || r.Uncertainty > 0.01 {
			t.Errorf("configured %g: uncertainty %.4f ppm", configured, r.Uncertainty)
		}
		if r.SNRdB < 30 || r.Configured != configured || r.TunedHz != 2_412_345_678-31_250 {
			t.Errorf("configured %g: %+v", configured, *r)
		}
	}
}

// TestMeasurePPMBursts: a chip without the stream is measured on bursts,
// with the carrier 1 MHz above the centre, away from the burst's DC.
func TestMeasurePPMBursts(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Info = "C6SDR 6 burst 16380"
	b.PPM, b.Noise = -4.2, 0.02
	b.DC = complex(0.2, -0.1)
	b.ToneHz, b.ToneAmp = 2_437_123_456, 0.3
	d := openFake(t, b, Spec{})
	r, err := MeasurePPM(context.Background(), d, PPMOptions{CarrierHz: 2_437_123_456, GainTenth: 300, For: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if r.Stream || r.RateHz != 16_000_000 || r.ExpectedHz != 1_000_000 {
		t.Errorf("%+v, want bursts at 16 MS/s with the carrier 1 MHz above the centre", *r)
	}
	if math.Abs(r.PPM+4.2) > 0.05 {
		t.Errorf("measured %.4f ppm, want -4.2 (carrier at %.1f Hz)", r.PPM, r.MeasuredHz)
	}
	if r.Estimates < 3 {
		t.Errorf("%d bursts measured", r.Estimates)
	}
}

// TestMeasurePPMRefusesNoCarrier: with no carrier where it should be, or
// one too far off to be the reference, the measurement says so instead of
// reading the noise.
func TestMeasurePPMRefusesNoCarrier(t *testing.T) {
	for _, c := range []struct {
		name string
		hz   float64
		amp  float64
	}{
		{"absent", 2_412_000_000, 0},
		{"too far off", 2_412_000_000 + 120_000, 0.3},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := espsdrtest.NewBoard(t)
			b.Noise = 0.05
			b.ToneHz, b.ToneAmp = c.hz, c.amp
			withBoard(t, b, serialport.KindUSBSerialJTAG)
			d, err := Open(Spec{Port: "/dev/ttyACM9"}, quiet)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { d.Close() })
			_, err = MeasurePPM(context.Background(), d, PPMOptions{CarrierHz: 2_412_000_000, GainTenth: 300, For: 500 * time.Millisecond})
			if err == nil || !strings.Contains(err.Error(), "dB over the noise") {
				t.Fatalf("err %v, want the carrier refused as too weak", err)
			}
		})
	}
}
