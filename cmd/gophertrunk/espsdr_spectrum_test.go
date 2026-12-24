package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/listen"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

const espSerial = "espsdr:ttyFAKE0"

// espSpectrumRig is a daemon whose one radio is a fake ESP-SDR board tuned
// to 2440 MHz, and the Spectrum provider the API would get.
func espSpectrumRig(t *testing.T) (*Daemon, *spectrumProvider, *espsdrtest.Board) {
	t.Helper()
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	d, err := NewDaemon(espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", CenterFreqHz: 2_440_000_000}), "espsdr-spectrum-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	p := newSpectrumProvider(d.pool, d.iqBrokers, nil, quietLog())
	p.viewerIQ = d.acquireViewerIQ
	return d, p, b
}

func firstSpectrumFrame(t *testing.T, ch <-chan api.SpectrumFrame) api.SpectrumFrame {
	t.Helper()
	select {
	case f, ok := <-ch:
		if !ok {
			t.Fatal("spectrum stream closed")
		}
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("no spectrum frame")
	}
	return api.SpectrumFrame{}
}

func capCommands(b *espsdrtest.Board) int {
	n := 0
	for _, c := range b.Commands() {
		if strings.HasPrefix(c, "CAP16 ") || strings.HasPrefix(c, "CAP20 ") {
			n++
		}
	}
	return n
}

// specAfterLastCapture reports whether the board was sent a SPEC command
// after its last capture.
func specAfterLastCapture(b *espsdrtest.Board) bool {
	lastCap, lastSpec := -1, -1
	for i, c := range b.Commands() {
		switch {
		case strings.HasPrefix(c, "CAP16 ") || strings.HasPrefix(c, "CAP20 "):
			lastCap = i
		case strings.HasPrefix(c, "SPEC "):
			lastSpec = i
		}
	}
	return lastCap >= 0 && lastSpec > lastCap
}

// TestSpectrumViewUsesTheBoardsFFT: at a size the board offers, the view's
// frames come from the board's own FFT (no IQ bursts cross the line), are
// stamped with its LO, and are shared by every view at that size; another
// size waits its turn.
func TestSpectrumViewUsesTheBoardsFFT(t *testing.T) {
	_, p, b := espSpectrumRig(t)
	frames, cleanup, err := p.OpenStream(context.Background(), espSerial, 2048, 20)
	if err != nil {
		t.Fatal(err)
	}
	f := firstSpectrumFrame(t, frames)
	if f.CenterHz != 2_440_000_000 || f.SampleRateHz != 16_000_000 || len(f.Bins) != 2048 {
		t.Fatalf("frame at %d Hz, %d S/s, %d bins", f.CenterHz, f.SampleRateHz, len(f.Bins))
	}
	// The board's tone, 300 kHz above the LO: bin 1024 + 300/7.8125.
	best := 0
	for i, v := range f.Bins {
		if v > f.Bins[best] {
			best = i
		}
	}
	if want := 1024 + 38; best < want-1 || best > want+1 {
		t.Errorf("tone at bin %d, want about %d", best, want)
	}
	if n := capCommands(b); n != 0 {
		t.Errorf("%d IQ captures for an on-chip spectrum view", n)
	}

	second, cleanup2, err := p.OpenStream(context.Background(), espSerial, 2048, 20)
	if err != nil {
		t.Fatal(err)
	}
	firstSpectrumFrame(t, second)
	if runs := b.SpecRuns(); runs != 1 {
		t.Errorf("%d SPEC runs for two views at one size, want 1", runs)
	}
	if _, _, err := p.OpenStream(context.Background(), espSerial, 1024, 20); err == nil || !strings.Contains(err.Error(), "one size at a time") {
		t.Errorf("a 1024-bin view beside a 2048-bin one: %v", err)
	}
	cleanup()
	firstSpectrumFrame(t, second) // the other view keeps its frames
	cleanup2()

	// Once both have closed, the board answers commands again.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := p.Tune(espSerial, 2_430_000_000); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the board does not take a retune after the views closed: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !slices.Contains(b.Commands(), "FREQ 2430") {
		t.Error("no FREQ after the views closed")
	}
}

// TestSpectrumViewOfBurstsAndRefusals: a size the board does not compute
// comes from IQ bursts; an FFT longer than a burst is refused, as are
// listening and the demodulating views; the device row says what the board
// is.
func TestSpectrumViewOfBurstsAndRefusals(t *testing.T) {
	_, p, b := espSpectrumRig(t)

	frames, cleanup, err := p.OpenStream(context.Background(), espSerial, 128, 20)
	if err != nil {
		t.Fatal(err)
	}
	if f := firstSpectrumFrame(t, frames); len(f.Bins) != 128 || f.CenterHz != 2_440_000_000 {
		t.Errorf("burst frame: %d bins at %d Hz", len(f.Bins), f.CenterHz)
	}
	cleanup()
	if capCommands(b) == 0 {
		t.Error("a 128-bin view (not computed on chip) captured no bursts")
	}
	if b.SpecRuns() != 0 {
		t.Errorf("%d SPEC runs for a size the board does not offer", b.SpecRuns())
	}

	if _, _, err := p.OpenStream(context.Background(), espSerial, 16384, 20); err == nil || !strings.Contains(err.Error(), "bursts of 8192") {
		t.Errorf("a 16384-point FFT over 8192-sample bursts: %v", err)
	}

	_, _, _, err = p.OpenListen(context.Background(), espSerial, api.ListenRequest{FreqHz: 0, Mode: listen.ModeNFM})
	var refused *api.ListenRefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "bursts") {
		t.Errorf("listen on a burst board: %v", err)
	}

	// The row is found by serial: the driver registry is global to the test
	// binary, so devices other tests registered are listed beside it.
	devs := p.Devices()
	i := slices.IndexFunc(devs, func(d api.SpectrumDevice) bool { return d.Serial == espSerial })
	if i < 0 {
		t.Fatalf("no row for %s in %+v", espSerial, devs)
	}
	if d := devs[i]; d.BurstSamples != 8192 || !slices.Equal(d.OnChipFFTSizes, []int{256, 512, 1024, 2048}) ||
		d.CenterHz != 2_440_000_000 || d.Role != "dedicated" {
		t.Errorf("device row %+v", d)
	}
	for _, d := range devs {
		if d.Serial != espSerial && (d.BurstSamples != 0 || len(d.OnChipFFTSizes) != 0) {
			t.Errorf("a continuous SDR listed as a burst board: %+v", d)
		}
	}
}

// TestCaptureFromABurstBoard: a Signal Lab capture of a burst board runs
// for the seconds asked (wall-clock time: the board never delivers its
// rate) and writes whole bursts; a Spectrum view on the board's own FFT
// pauses for it and comes back.
func TestCaptureFromABurstBoard(t *testing.T) {
	d, p, b := espSpectrumRig(t)
	frames, cleanup, err := p.OpenStream(context.Background(), espSerial, 2048, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	firstSpectrumFrame(t, frames)

	cp := newCaptureProvider(d.pool, d.iqBrokers, quietLog())
	cp.viewerIQ = d.acquireViewerIQ
	var chunks, samples int
	start := time.Now()
	rate, center, err := cp.CaptureStream(context.Background(), espSerial, 1, func(c []complex64) error {
		chunks++
		samples += len(c)
		if len(c) != 8192 {
			t.Errorf("a chunk of %d samples, want whole 8192-sample bursts", len(c))
		}
		return nil
	})
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if rate != 16_000_000 || center != 2_440_000_000 {
		t.Errorf("capture at %d S/s, %d Hz", rate, center)
	}
	if chunks == 0 || took < 900*time.Millisecond || took > 3*time.Second {
		t.Errorf("%d bursts in %v, want some in about 1 s", chunks, took)
	}
	if capCommands(b) == 0 {
		t.Error("no captures sent to the board")
	}

	// The spectra resume once the capture has let go of the board: a SPEC
	// command follows the last capture. The stream's own goroutine sends it
	// a moment after CaptureStream returns, so counting SPEC runs from the
	// return missed a resume that came first (#1594's 32-bit CI run).
	deadline := time.Now().Add(5 * time.Second)
	for !specAfterLastCapture(b) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !specAfterLastCapture(b) {
		t.Fatal("the on-chip spectra did not resume after the capture")
	}
	firstSpectrumFrame(t, frames)
}
