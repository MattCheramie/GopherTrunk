package espsdr

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/spectrum"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/window"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

func nextFrame(t *testing.T, ch <-chan SpectrumFrame) SpectrumFrame {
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
	return SpectrumFrame{}
}

// frameAt waits for a frame whose LO is centerHz (a retune restarts the run,
// and frames already on their way carry the old one).
func frameAt(t *testing.T, ch <-chan SpectrumFrame, centerHz uint64) SpectrumFrame {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f, ok := <-ch:
			if !ok {
				t.Fatal("spectrum stream closed")
			}
			if f.CenterHz == centerHz {
				return f
			}
		case <-deadline:
			t.Fatalf("no frame at %d Hz", centerHz)
		}
	}
}

func peak(bins []float32) int {
	best := 0
	for i, v := range bins {
		if v > bins[best] {
			best = i
		}
	}
	return best
}

// TestSpectrumSizesFromSPECINFO: the sizes come from the board's own
// SPECINFO? reply, at the current rate; firmware without SPECCAPS, and a
// board kept to burst spectra, offer none and are not asked.
func TestSpectrumSizesFromSPECINFO(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.SpecInfo = `SPECINFO {"continuous":false,"transports":["USB"],"profiles":[[16000000,6,256,1,1],[16000000,6,1024,1,1],[40000000,1,512,1,1]]}`
	d := openFake(t, b, Spec{})
	if got := d.SpectrumSizes(); !slices.Equal(got, []int{256, 1024}) {
		t.Errorf("sizes at 16 MS/s = %v", got)
	}
	if d.SpectrumContinuous(256) {
		t.Error("a snapshot profile reported continuous")
	}
	if err := d.SetSampleRate(40_000_000); err != nil {
		t.Fatal(err)
	}
	if got := d.SpectrumSizes(); !slices.Equal(got, []int{512}) {
		t.Errorf("sizes at 40 MS/s = %v", got)
	}
	n := 0
	for _, c := range b.Commands() {
		if c == "SPECINFO?" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("SPECINFO? sent %d times, want once (the reply is cached)", n)
	}

	old := espsdrtest.NewBoard(t)
	old.Caps = strings.Replace(old.Caps, " SPECCAPS", "", 1)
	if got := openFake(t, old, Spec{}).SpectrumSizes(); got != nil {
		t.Errorf("firmware without SPECCAPS offers %v", got)
	}
	bursts := espsdrtest.NewBoard(t)
	if got := openFake(t, bursts, Spec{BurstSpectraOnly: true}).SpectrumSizes(); got != nil {
		t.Errorf("BurstSpectraOnly offers %v", got)
	}
	for _, c := range append(old.Commands(), bursts.Commands()...) {
		if c == "SPECINFO?" {
			t.Error("a board with no on-chip spectra was asked SPECINFO?")
		}
	}
}

// TestStreamSpectrumMatchesHostFFT: an on-chip spectrum of a tone reads,
// bin for bin, what spectrum.PowerDB computes from a burst of the same air:
// the same peak bin (the board's Q is negated on the host, so a wrong
// mirror puts the tone on the other side of DC) at the same level.
func TestStreamSpectrumMatchesHostFFT(t *testing.T) {
	const n = 256
	b := espsdrtest.NewBoard(t)
	b.DC = 0
	b.ToneHz, b.ToneAmp = 2_442_250_000, 0.5 // +2.25 MHz: 36 bins of 62.5 kHz above the LO
	b.SetTones(espsdrtest.Tone{Hz: 2_436_000_000, Amp: 0.05})
	d := openFake(t, b, Spec{})
	if err := d.SetCenterFreqHz(2_440_000_000); err != nil {
		t.Fatal(err)
	}

	// The host's FFT of a burst.
	ctx, cancel := context.WithCancel(context.Background())
	iq := nextBurst(t, mustStream(t, d, ctx))[:n]
	cancel()
	win := window.Hann(n)
	var winSum float64
	for _, w := range win {
		winSum += w * w
	}
	host := make([]float32, n)
	spectrum.PowerDB(fft.New(n), win, winSum, iq, make([]complex128, n), make([]complex128, n), host)

	ch, err := d.StreamSpectrum(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	f := nextFrame(t, ch)
	if f.CenterHz != 2_440_000_000 || f.SampleRateHz != 16_000_000 || len(f.Codes) != n || f.FFTs != 1 {
		t.Fatalf("frame %+v", f)
	}
	chip := make([]float32, n)
	f.PowerDB(chip)

	if p, h := peak(chip), peak(host); p != h || h != n/2+36 {
		t.Fatalf("on-chip peak at bin %d, host peak at %d, want %d", p, h, n/2+36)
	}
	// The weak tone, 4 MHz below: 64 bins under DC.
	if chip[n/2-64] < chip[n/2-64-4]+20 {
		t.Errorf("the weak tone is missing on chip: %v at its bin, %v beside it", chip[n/2-64], chip[n/2-64-4])
	}
	// Level: within the codes' 0.5 dB steps plus the two Hann windows'
	// difference (periodic on the chip, symmetric on the host), where the
	// signal stands well over the quantization floor.
	for k := range n {
		if host[k] < -60 {
			continue
		}
		if d := math.Abs(float64(chip[k] - host[k])); d > 0.6 {
			t.Errorf("bin %d: on chip %.2f dB, host %.2f dB", k, chip[k], host[k])
		}
	}
}

func mustStream(t *testing.T, d *Device, ctx context.Context) <-chan []complex64 {
	t.Helper()
	ch, err := d.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// TestStreamSpectrumFollowsSettings: a retune stops the run (any byte stops
// it on the board), sends FREQ and starts it again; frames name the LO in
// whole megahertz with the crystal error applied. A rate without the size
// ends the stream.
func TestStreamSpectrumFollowsSettings(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.SpecInfo = `SPECINFO {"continuous":true,"transports":["USB"],"profiles":[[16000000,6,512,1,1],[40000000,1,256,1,1]]}`
	d := openFake(t, b, Spec{})
	if err := d.SetCenterFreqHz(2_440_000_000); err != nil {
		t.Fatal(err)
	}
	ch, err := d.StreamSpectrum(context.Background(), 512)
	if err != nil {
		t.Fatal(err)
	}
	frameAt(t, ch, 2_440_000_000)

	// 2450.3 MHz: the LO goes to 2450, the 0.3 MHz rest is the host's on a
	// burst and stays in the frame here (it says where its bins are).
	if err := d.SetCenterFreqHz(2_450_300_000); err != nil {
		t.Fatal(err)
	}
	frameAt(t, ch, 2_450_000_000)
	if err := d.SetPPM(10); err != nil {
		t.Fatal(err)
	}
	frameAt(t, ch, uint64(math.Round(2450e6*(1+10e-6))))
	if err := d.SetGain(200); err != nil {
		t.Fatal(err)
	}
	nextFrame(t, ch)
	if runs := b.SpecRuns(); runs != 4 {
		t.Errorf("%d SPEC runs, want 4 (start, retune, ppm, gain)", runs)
	}
	cmds := b.Commands()
	if i := slices.Index(cmds, "FREQ 2450"); i < 0 || !strings.HasPrefix(cmds[i-1], "SPEC ") {
		t.Errorf("FREQ was not sent between two runs: %q", cmds)
	}

	// 40 MS/s offers no 512-bin spectrum: the stream ends.
	if err := d.SetSampleRate(40_000_000); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-ch:
		for ok {
			_, ok = <-ch
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end at a rate without its size")
	}
	if _, err := d.StreamSpectrum(context.Background(), 512); err == nil {
		t.Error("a 512-bin stream started at 40 MS/s")
	}
}

// TestStreamSpectrumAndIQShareTheBoard: an IQ stream pauses the spectra
// (the board does one or the other) and they resume when it ends; only one
// spectrum stream runs at a time.
func TestStreamSpectrumAndIQShareTheBoard(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	ch, err := d.StreamSpectrum(context.Background(), 256)
	if err != nil {
		t.Fatal(err)
	}
	nextFrame(t, ch)
	if _, err := d.StreamSpectrum(context.Background(), 256); err == nil {
		t.Error("a second spectrum stream started")
	}

	ctx, cancel := context.WithCancel(context.Background())
	iq := mustStream(t, d, ctx)
	nextBurst(t, iq)
	nextBurst(t, iq)
	cancel()
	for range iq {
	}
	// Frames sent before the pause may still be waiting; then new ones come.
	before := b.SpecRuns()
	deadline := time.Now().Add(5 * time.Second)
	for b.SpecRuns() == before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if b.SpecRuns() != 2 {
		t.Fatalf("%d SPEC runs, want 2: the spectra did not resume after the IQ stream", b.SpecRuns())
	}
	nextFrame(t, ch)
	cmds := b.Commands()
	firstCap := slices.IndexFunc(cmds, func(c string) bool { return strings.HasPrefix(c, "CAP") })
	if firstCap < 0 || slices.IndexFunc(cmds[firstCap:], func(c string) bool { return strings.HasPrefix(c, "SPEC ") }) < 0 {
		t.Errorf("no SPEC after the captures: %q", cmds)
	}
}

// TestStreamSpectrumRecovers: a damaged frame is skipped, a stop whose
// SPECEND never comes is resynchronized with SYNC, and a run the board ends
// on its own is started again, up to a limit.
func TestStreamSpectrumRecovers(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	b.SetSpecCorruptFrame(1)
	ch, err := d.StreamSpectrum(context.Background(), 256)
	if err != nil {
		t.Fatal(err)
	}
	if f := nextFrame(t, ch); f.Seq != 1 {
		t.Errorf("first frame delivered is %d, want 1 (frame 0 was damaged)", f.Seq)
	}

	b.SetSpecNoEnd(1)
	if err := d.SetCenterFreqHz(2_430_000_000); err != nil {
		t.Fatalf("retune after a lost SPECEND: %v", err)
	}
	frameAt(t, ch, 2_430_000_000)
	if !slices.ContainsFunc(b.Commands(), func(c string) bool { return strings.HasPrefix(c, "SYNC ") }) {
		t.Error("no SYNC after the lost SPECEND")
	}

	b.SetSpecEndOnOwn(1, 2)
	before := b.SpecRuns()
	deadline := time.Now().Add(5 * time.Second)
	for b.SpecRuns() == before && time.Now().Before(deadline) {
		nextFrame(t, ch)
	}
	if b.SpecRuns() == before {
		t.Fatal("a run the board ended was not started again")
	}
	nextFrame(t, ch)

	// A board that keeps ending its runs: the stream gives up.
	b.SetSpecEndOnOwn(100, 0)
	select {
	case <-func() chan struct{} {
		done := make(chan struct{})
		go func() {
			for range ch {
			}
			close(done)
		}()
		return done
	}():
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not give up on a board that keeps ending its runs")
	}
	// The board still answers commands afterwards.
	if err := d.SetCenterFreqHz(2_440_000_000); err != nil {
		t.Errorf("the board does not answer after the stream gave up: %v", err)
	}
}

// TestStreamSpectrumEnds: cancelling the context stops the run on the
// board (stopped by host) and closes the channel; Close does as much.
func TestStreamSpectrumEnds(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := d.StreamSpectrum(ctx, 1024)
	if err != nil {
		t.Fatal(err)
	}
	nextFrame(t, ch)
	cancel()
	for range ch {
	}
	if err := d.SetGain(100); err != nil {
		t.Fatalf("the board does not answer after the stream ended: %v", err)
	}
	if runs := b.SpecRuns(); runs != 1 {
		t.Errorf("%d runs after the stream ended", runs)
	}

	ch, err = d.StreamSpectrum(context.Background(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	nextFrame(t, ch)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if cmds := b.Commands(); cmds[len(cmds)-1] != "RELEASE" {
		t.Errorf("last command %q, want RELEASE after the run stopped", cmds[len(cmds)-1])
	}
}
