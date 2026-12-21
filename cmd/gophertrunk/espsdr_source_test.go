package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// useFakeESPSDR makes -espsdr open b instead of a serial port.
func useFakeESPSDR(t *testing.T, b *espsdrtest.Board) {
	t.Helper()
	old := openESPSDR
	openESPSDR = func(spec espsdr.Spec, log *slog.Logger) (*espsdr.Device, error) {
		p, err := b.Open(spec.Port, espsdr.DefaultBaud)
		if err != nil {
			return nil, err
		}
		return espsdr.OpenPort(p, spec, log)
	}
	t.Cleanup(func() { openESPSDR = old })
}

// TestOpenSourceDeviceTakesOneSource: -espsdr is one more source, and naming
// two is refused before anything is opened.
func TestOpenSourceDeviceTakesOneSource(t *testing.T) {
	for _, src := range []sdrSource{
		{espsdr: "/dev/ttyACM0", iio: "192.168.2.1"},
		{espsdr: "/dev/ttyACM0", rtlTCP: "127.0.0.1:1234"},
		{espsdr: "/dev/ttyACM0", serial: "00000001"},
	} {
		_, _, err := openSourceDevice(src, quietLog())
		if err == nil || !strings.Contains(err.Error(), "-espsdr") || !strings.Contains(err.Error(), "mutually exclusive") {
			t.Errorf("%+v: err = %v, want the four flags named as mutually exclusive", src, err)
		}
	}
}

// TestOpenSourceDeviceOpensAnESPSDRBoard: the board opens as a burst source
// named by its chip and port.
func TestOpenSourceDeviceOpensAnESPSDRBoard(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	dev, name, err := openSourceDevice(sdrSource{espsdr: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if name != "ESP32-S3 on /dev/ttyFAKE0" {
		t.Errorf("name %q", name)
	}
	burst, ok := dev.(burstSource)
	if !ok {
		t.Fatalf("%T is not a burst source", dev)
	}
	if n := burst.BurstSamples(); n != 8192 {
		t.Errorf("burst of %d samples, want 8192 (the largest power of two the S3 takes)", n)
	}
	if hw, err := burst.ActualSampleRate(); err != nil || hw != 16_000_000 {
		t.Errorf("opened at %d S/s (%v), want 16 MS/s", hw, err)
	}
}

// TestBurstFFTCheck: an FFT frame longer than a burst would straddle the gap
// between two bursts, so the plan is refused with the bin width that fits.
func TestBurstFFTCheck(t *testing.T) {
	r, _ := powersweep.ParseRange("2400M:2410M:1k")
	plan, err := powersweep.NewPlan(r, 16e6, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if plan.FFTSize <= 8192 {
		t.Fatalf("test plan has a %d-point FFT; want one longer than a burst", plan.FFTSize)
	}
	err = burstFFTCheck(plan, 8192)
	if err == nil || !strings.Contains(err.Error(), "at least 1953 Hz") {
		t.Fatalf("err = %v, want a refusal naming 1953 Hz bins", err)
	}
	r, _ = powersweep.ParseRange("2400M:2410M:100k")
	plan, err = powersweep.NewPlan(r, 16e6, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if err := burstFFTCheck(plan, 8192); err != nil {
		t.Fatalf("a %d-point FFT within an 8192-sample burst was refused: %v", plan.FFTSize, err)
	}
}

type fakeBurstSource struct {
	samples int
	rate    uint32
}

func (f fakeBurstSource) BurstSamples() int                 { return f.samples }
func (f fakeBurstSource) ActualSampleRate() (uint32, error) { return f.rate, nil }

// TestBurstCaptureSettings: `capture` takes the board's rate and 64 bursts
// unless told otherwise, and refuses every option that filters the stream.
func TestBurstCaptureSettings(t *testing.T) {
	src := fakeBurstSource{samples: 8192, rate: 16_000_000}

	rate, seconds := uint(2_400_000), 0.0
	if err := burstCaptureSettings(map[string]bool{}, src, &rate, &seconds, false); err != nil {
		t.Fatal(err)
	}
	if rate != 16_000_000 {
		t.Errorf("rate %d, want the board's 16 MS/s", rate)
	}
	if want := 64 * 8192 / 16e6; math.Abs(seconds-want) > 1e-12 {
		t.Errorf("seconds %g, want %g (64 bursts)", seconds, want)
	}

	rate, seconds = 40_000_000, 2
	if err := burstCaptureSettings(map[string]bool{"sample-rate": true, "seconds": true}, src, &rate, &seconds, false); err != nil {
		t.Fatal(err)
	}
	if rate != 40_000_000 || seconds != 2 {
		t.Errorf("explicit flags changed: rate %d, seconds %g", rate, seconds)
	}

	err := burstCaptureSettings(map[string]bool{}, src, &rate, &seconds, true)
	if err == nil || !strings.Contains(err.Error(), "smears") {
		t.Errorf("err = %v, want filtering refused", err)
	}
}

// TestPowerSweepOverESPSDR sweeps the fake board through the same path
// `power -espsdr` takes: the board's own rate, the burst settle, each hop
// tuned to the board's whole MHz with the rest mixed on the host. The tone
// must land in its bin, and every hop must have been tuned.
func TestPowerSweepOverESPSDR(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz = 2_441_700_000
	sweepFakeESPSDR(t, b, "2430M:2450M:100k")
}

// TestPowerSweepOverESPSDRAtFiveGHz: an ESP32-C5 swept through 5780–5830 MHz,
// above what a uint32 of Hz holds. Each hop reaches the board as its own FREQ
// in whole MHz, and the tone lands in its bin.
func TestPowerSweepOverESPSDRAtFiveGHz(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Info = "C5SDR 6 burst 16380"
	b.Limits = `LIMITS {"gain":[0,82,1],"bandwidth":[11,48,1,0],"rates":[80000000,40000000,20000000,10000000,8000000,4000000],"bits":[8,10]}`
	b.BandwidthMin, b.BandwidthMax = 11, 48
	b.ToneHz = 5_805_250_000
	freqs := sweepFakeESPSDR(t, b, "5780M:5830M:100k")
	for _, f := range freqs {
		mhz, err := strconv.Atoi(strings.TrimPrefix(f, "FREQ "))
		if err != nil || mhz < 5770 || mhz > 5840 {
			t.Fatalf("board saw %q, want every hop between 5770 and 5840 MHz", freqs)
		}
	}
}

// sweepFakeESPSDR sweeps b through rangeSpec the way `power -espsdr` does,
// requires the board's tone in its bin, and returns the FREQ commands the
// board saw.
func sweepFakeESPSDR(t *testing.T, b *espsdrtest.Board, rangeSpec string) []string {
	t.Helper()
	useFakeESPSDR(t, b)
	dev, _, err := openSourceDevice(sdrSource{espsdr: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	burst := dev.(burstSource)
	rate, _ := burst.ActualSampleRate()
	r, err := powersweep.ParseRange(rangeSpec)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := powersweep.NewPlan(r, float64(rate), 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if err := burstFFTCheck(plan, burst.BurstSamples()); err != nil {
		t.Fatal(err)
	}
	if err := powerRangeCheck(dev, plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Hops) < 2 {
		t.Fatalf("plan has %d hops; want a retune in the test", len(plan.Hops))
	}
	if err := dev.SetSampleRate(rate); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	src, err := newPowerIQSource(ctx, dev, rate, powerSettleBurst, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	var out, notes bytes.Buffer
	w := bufio.NewWriter(&out)
	sched := powerSchedule{every: time.Second, single: true, link: powerLink{burstSamples: burst.BurstSamples()}}
	in := powersweep.Integration{Samples: 4 * burst.BurstSamples(), MaxTuneHz: powerTuneTop(dev)}
	err = runPowerSweeps(ctx, src, plan, in, sched, w, &notes, time.Now, sleepCtx, nil)
	if err != nil {
		t.Fatal(err)
	}

	var freqs []string
	for _, c := range b.Commands() {
		if strings.HasPrefix(c, "FREQ ") {
			freqs = append(freqs, c)
		}
	}
	if len(freqs) < len(plan.Hops) {
		t.Errorf("board saw %v, want a FREQ per hop (%d)", freqs, len(plan.Hops))
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(plan.Hops) {
		t.Fatalf("%d CSV lines, want %d:\n%s", len(lines), len(plan.Hops), out.String())
	}
	bestDB, bestHz := -999.0, 0.0
	for _, line := range lines {
		f := strings.Split(line, ", ")
		low, _ := strconv.ParseFloat(f[2], 64)
		step, _ := strconv.ParseFloat(f[4], 64)
		for j, v := range f[6:] {
			db, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatalf("bad dB %q in %q", v, line)
			}
			if db > bestDB {
				bestDB, bestHz = db, low+float64(j)*step
			}
		}
	}
	if math.Abs(bestHz-b.ToneHz) > plan.BinHz {
		t.Fatalf("loudest bin %.1f dBFS at %.0f Hz, want the tone at %.0f", bestDB, bestHz, b.ToneHz)
	}
	if strings.Contains(notes.String(), "USB link") || strings.Contains(notes.String(), "network") {
		t.Errorf("a burst source got the short-source note: %q", notes.String())
	}
	return freqs
}

// TestCaptureBurstStallEndsTheRecording: a burst source delivers far less
// than real time, so `capture` waits on a stall instead of a deadline, and
// a board that stops sending ends the recording with an error that says so.
func TestCaptureBurstStallEndsTheRecording(t *testing.T) {
	src := make(chan []complex64, 4)
	burst := make([]complex64, 256)
	for i := range burst {
		burst[i] = complex(0.1, 0)
	}
	// 1 s at 1 MS/s is 3907 bursts; deliver three, one every 30 ms: far
	// below real time, yet no stall.
	go func() {
		for range 3 {
			src <- burst
			time.Sleep(30 * time.Millisecond)
		}
	}()
	var got int
	sink := func(c []complex64) error { got += len(c); return nil }
	written, _, err := captureStreamSinks(context.Background(), []captureOutput{{sink: sink}}, src, 1_000_000, 1, 200*time.Millisecond)
	if !errors.Is(err, errCaptureStalled) {
		t.Fatalf("err = %v, want errCaptureStalled", err)
	}
	if written[0] != 3*256 || got != 3*256 {
		t.Fatalf("wrote %d (%d to the sink), want the three bursts (768)", written[0], got)
	}
}
