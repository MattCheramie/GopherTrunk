package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/listen"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// TestListenOverAnESPSDRStream: `listen -espsdr` runs the S3's continuous
// stream at 250 kS/s, tuned straight onto the channel (the board keeps its
// own DC out of the band), and a carrier 1 kHz above the frequency comes
// out of USB as a 1 kHz tone.
func TestListenOverAnESPSDRStream(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz, b.ToneAmp = 2_350_501_000, 0.3
	useFakeESPSDR(t, b)
	dev, _, err := openSourceDevice(sdrSource{espsdr: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if err := listenCmdESPCheck(dev, listenCmdESPRate); err != nil {
		t.Fatal(err)
	}
	if _, burst := sdr.IsBurstDevice(dev); burst {
		t.Fatal("the board still delivers bursts at 250 kS/s")
	}
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: 2_350_500_000, mode: listen.ModeUSB, sdrRateHz: listenCmdESPRate, offset: "auto", gainTenthDB: 600,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if ses.offsetHz != 0 {
		t.Errorf("offset %.0f Hz, want the tuner on the channel", ses.offsetHz)
	}
	sink := &memSink{}
	cfg := listenTestConfig(ses, 1.0)
	if _, err := listenCmdStream(context.Background(), dev, ses.rx, ses.rs, cfg, sink); err != nil {
		t.Fatal(err)
	}
	if level := tailToneLevel(t, sink.samples(), ses.audioRateHz); level < 0.05 {
		t.Errorf("1 kHz tone at %.3f of full scale: the carrier did not come through", level)
	}
	for _, want := range []string{"FOFS -500", "FREQ 2347", "IQS 0 64 8 6 7 2", "GAIN MANUAL 60"} {
		found := false
		for _, c := range b.Commands() {
			found = found || c == want
		}
		if !found {
			t.Errorf("no %q in %q", want, b.Commands())
		}
	}
}

// TestListenRefusesESPSDRBursts: a chip without the stream, and an S3 at a
// burst rate, are refused with what listen needs.
func TestListenRefusesESPSDRBursts(t *testing.T) {
	c6 := espsdrtest.NewBoard(t)
	c6.Info = "C6SDR 6 burst 16380"
	c6.Version = `VERSION {"revision":"3ab3b65","build_date":"2026-11-16","build_timestamp":"2026-11-16T21:13:26Z","profile":"esp32c6"}`
	useFakeESPSDR(t, c6)
	dev, _, err := openSourceDevice(sdrSource{espsdr: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	err = listenCmdESPCheck(dev, listenCmdESPRate)
	if err == nil || !strings.Contains(err.Error(), "continuous IQ") {
		t.Errorf("C6: %v", err)
	}
	_ = dev.Close()

	s3 := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, s3)
	dev, _, err = openSourceDevice(sdrSource{espsdr: "/dev/ttyFAKE1"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	err = listenCmdESPCheck(dev, 16_000_000)
	if err == nil || !strings.Contains(err.Error(), "burst rates") || !strings.Contains(err.Error(), "250000") {
		t.Errorf("S3 at 16 MS/s: %v", err)
	}
}

// TestESPSourceAtRate: `power` and `capture` treat an S3 given a stream
// rate as a continuous source, and at its burst rates (or with no rate,
// the 16 MS/s it opens at) as a burst source.
func TestESPSourceAtRate(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	dev, _, err := openSourceDevice(sdrSource{espsdr: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	for _, c := range []struct {
		explicit bool
		rate     uint32
		burst    bool
	}{
		{false, 2_400_000, true}, // no -rate: the board's own 16 MS/s
		{true, 125_000, false},
		{true, 40_000_000, true},
	} {
		_, esp, burst, err := espSourceAt(dev, c.explicit, c.rate)
		if err != nil || !esp || burst != c.burst {
			t.Errorf("rate %d (explicit %v): esp %v burst %v (%v), want burst %v", c.rate, c.explicit, esp, burst, err, c.burst)
		}
	}
}

// TestESPSDRPPMCommand: `espsdr ppm` measures the board's crystal against
// the carrier and prints the line for its sdr.esp_sdr entry.
func TestESPSDRPPMCommand(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.PPM, b.Noise = -2.35, 0.02
	b.ToneHz, b.ToneAmp = 2_441_000_000, 0.3
	useFakeESPSDR(t, b)
	d, err := openESPSDR(espsdr.Spec{Port: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var w, errw strings.Builder
	code := espsdrPPM(context.Background(), d, espsdr.PPMOptions{CarrierHz: 2_441_000_000, GainTenth: 300, For: time.Second}, &w, &errw)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errw.String())
	}
	for _, want := range []string{"on the continuous stream", "crystal:    -2.35", "config:     ppm: -2.35"} {
		if !strings.Contains(w.String()+errw.String(), want) {
			t.Errorf("output lacks %q:\n%s%s", want, errw.String(), w.String())
		}
	}
}

// TestSetToolPPM: -ppm takes a fraction on a board that takes one, and a
// whole-ppm driver refuses a fraction rather than rounding it.
func TestSetToolPPM(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz, b.ToneAmp = 2_350_025_000, 0.3
	useFakeESPSDR(t, b)
	d, err := openESPSDR(espsdr.Spec{Port: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := setToolPPM(d, 1.5); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSampleRate(250_000); err != nil {
		t.Fatal(err)
	}
	if err := d.SetCenterFreqHz(2_350_000_000); err != nil {
		t.Fatal(err)
	}
	// 2350 MHz / (1 + 1.5e-6) - 4 MHz: FOFS -4 kHz under 2346 MHz.
	if !slices.Contains(b.Commands(), "FOFS -4") {
		t.Errorf("no FOFS -4 in %q: the fraction did not reach the tuning", b.Commands())
	}
	whole := &ppmRecorder{}
	if err := setToolPPM(whole, 1.5); err == nil {
		t.Error("a whole-ppm driver took 1.5")
	}
	if err := setToolPPM(whole, -3); err != nil || whole.ppm != -3 {
		t.Errorf("whole ppm: %v, set %d", err, whole.ppm)
	}
}

// ppmRecorder is a device whose driver takes whole ppm.
type ppmRecorder struct {
	sdr.Device
	ppm int
}

func (p *ppmRecorder) SetPPM(ppm int) error { p.ppm = ppm; return nil }
