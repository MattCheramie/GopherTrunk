package espsdr

import (
	"context"
	"math"
	"math/cmplx"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// collect reads chunks until it holds n samples, returning them joined and
// the chunk lengths.
func collect(t *testing.T, ch <-chan []complex64, n int) ([]complex64, []int) {
	t.Helper()
	var out []complex64
	var lens []int
	deadline := time.After(10 * time.Second)
	for len(out) < n {
		select {
		case c, ok := <-ch:
			if !ok {
				t.Fatalf("stream closed after %d samples", len(out))
			}
			out = append(out, c...)
			lens = append(lens, len(c))
		case <-deadline:
			t.Fatalf("only %d of %d samples", len(out), n)
		}
	}
	return out, lens
}

// toneHz measures a lone tone's frequency from the mean phase step, and
// returns the largest step's distance from the mean (a phase jump at a
// chunk edge or a gap shows there).
func toneHz(iq []complex64, rate float64) (hz, worstRad float64) {
	steps := make([]float64, 0, len(iq)-1)
	var sum float64
	for i := 1; i < len(iq); i++ {
		d := cmplx.Phase(complex128(iq[i]) * cmplx.Conj(complex128(iq[i-1])))
		steps = append(steps, d)
		sum += d
	}
	mean := sum / float64(len(steps))
	for _, d := range steps {
		worstRad = max(worstRad, math.Abs(d-mean))
	}
	return mean / (2 * math.Pi) * rate, worstRad
}

func streamFake(t *testing.T, b *espsdrtest.Board, spec Spec, rate uint32, hz uint64) (*Device, <-chan []complex64) {
	t.Helper()
	d := openFake(t, b, spec)
	if err := d.SetSampleRate(rate); err != nil {
		t.Fatal(err)
	}
	if err := d.SetCenterFreqHz(hz); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch, err := d.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return d, ch
}

// TestStreamRateGivesContinuousIQ: at 250 kS/s an S3 streams. The LO goes
// 4 MHz below the centre in whole MHz plus FOFS kilohertz, the stream is
// IQS mode 2 at 8 bits, the board's DC stays out of the band, the tone
// lands where it is on the air to well under a hertz (the host mixes the
// last few hundred hertz), and the samples run on with no phase jumps.
func TestStreamRateGivesContinuousIQ(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.IQSFirstIndex = 37
	b.ToneHz, b.ToneAmp = 2_440_163_456, 0.5 // 40 kHz above the centre
	d, ch := streamFake(t, b, Spec{}, 250_000, 2_440_123_456)

	if n, burst := sdr.IsBurstDevice(d); burst || n != 0 {
		t.Errorf("a streaming board reads as a burst device (%d)", n)
	}
	iq, lens := collect(t, ch, 60_000)
	hz, worst := toneHz(iq, 250_000)
	if math.Abs(hz-40_000) > 0.5 {
		t.Errorf("tone at %.3f Hz, want 40000", hz)
	}
	if worst > 0.05 {
		t.Errorf("a phase step %.3f rad from the mean: the stream is not continuous", worst)
	}
	var mean complex128
	for _, s := range iq {
		mean += complex128(s)
	}
	if m := cmplx.Abs(mean / complex(float64(len(iq)), 0)); m > 0.01 {
		t.Errorf("mean %.4f: the board's DC is in the band", m)
	}
	if len(lens) < 2 || lens[0] < 5000 {
		t.Errorf("chunks %v, want about 20 ms (5000 samples) each", lens)
	}
	if got := b.LO(); got != 2_436_123_000 {
		t.Errorf("LO at %.0f Hz, want 2436.123 MHz", got)
	}
	cmds := b.Commands()
	for _, want := range []string{"FOFS 123", "FREQ 2436", "IQS 0 64 8 6 7 2"} {
		if !slices.Contains(cmds, want) {
			t.Errorf("no %q in %q", want, cmds)
		}
	}
	if i, j := slices.Index(cmds, "FOFS 123"), slices.Index(cmds, "FREQ 2436"); i > j {
		t.Error("FREQ before FOFS: the offset applies from the next tune")
	}
	if st := d.StreamStats(); st.Gaps != 0 || st.LostSamples != 0 || st.Samples == 0 {
		t.Errorf("stats %+v", st)
	}
}

// TestStreamLowerRateIs16Bits: below 250 kS/s the stream runs at 16 bits,
// and its scale matches the bursts': a 0.5 tone reads 0.5.
func TestStreamLowerRateIs16Bits(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz, b.ToneAmp = 2_350_010_000, 0.5
	_, ch := streamFake(t, b, Spec{}, 62_500, 2_350_000_000)
	iq, _ := collect(t, ch, 20_000)
	if !slices.Contains(b.Commands(), "IQS 0 256 16 6 0 2") {
		t.Errorf("no 16-bit IQS in %q", b.Commands())
	}
	var p float64
	for _, s := range iq {
		p += real(complex128(s) * cmplx.Conj(complex128(s)))
	}
	if amp := math.Sqrt(p / float64(len(iq))); math.Abs(amp-0.5) > 0.005 {
		t.Errorf("tone amplitude %.4f, want 0.5", amp)
	}
	if hz, _ := toneHz(iq, 62_500); math.Abs(hz-10_000) > 0.5 {
		t.Errorf("tone at %.3f Hz, want 10000", hz)
	}
}

// TestStreamFractionalPPM: a crystal 1.07 ppm slow, set as a fraction at
// open, is taken out of the LO and of the output rate.
func TestStreamFractionalPPM(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.PPM = -1.07
	b.ToneHz, b.ToneAmp = 2_350_025_000, 0.5
	_, ch := streamFake(t, b, Spec{PPM: -1.07}, 125_000, 2_350_000_000)
	iq, _ := collect(t, ch, 40_000)
	// The board's output rate is 125 kS/s × (1 − 1.07e-6): read at that.
	if hz, _ := toneHz(iq, 125_000*(1-1.07e-6)); math.Abs(hz-25_000) > 0.5 {
		t.Errorf("tone at %.3f Hz, want 25000 (2.5 kHz would be the uncorrected crystal)", hz)
	}
}

// TestStreamCountsGaps: frames the board dropped and a frame damaged on the
// line are counted from the sample index, reported as IQ drops, and no
// chunk spans a gap.
func TestStreamCountsGaps(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz = 2_440_030_000
	d, ch := streamFake(t, b, Spec{Serial: "espsdr:gaps"}, 250_000, 2_440_000_000)
	collect(t, ch, 10_000)
	before := sdr.IQDropCount("espsdr:gaps")
	b.SetIQSDropFrames(3)
	collect(t, ch, 20_000)
	b.SetIQSCorruptFrame(1)
	collect(t, ch, 20_000)
	st := d.StreamStats()
	if st.LostSamples != 4*512 || st.Gaps != 2 || st.CRCErrors < 1 {
		t.Errorf("stats %+v, want 2048 samples lost in 2 gaps and a damaged frame", st)
	}
	if got := sdr.IQDropCount("espsdr:gaps") - before; got != 2 {
		t.Errorf("%d IQ drops reported, want 2", got)
	}
}

// TestStreamRetuneRestartsTheRun: a retune stops IQS, sends FOFS and FREQ,
// and starts it again; the samples that follow are at the new frequency.
func TestStreamRetuneRestartsTheRun(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz = 2_401_000_000
	d, ch := streamFake(t, b, Spec{}, 250_000, 2_400_960_000) // tone at +40 kHz
	iq, _ := collect(t, ch, 20_000)
	if hz, _ := toneHz(iq, 250_000); math.Abs(hz-40_000) > 1 {
		t.Fatalf("before the retune: tone at %.1f Hz", hz)
	}
	if err := d.SetCenterFreqHz(2_401_020_500); err != nil { // tone at −20.5 kHz
		t.Fatal(err)
	}
	if b.IQSRuns() != 2 {
		t.Errorf("%d IQS runs, want 2", b.IQSRuns())
	}
	// Drain what was queued before the retune, then measure.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		iq, _ = collect(t, ch, 20_000)
		if hz, _ := toneHz(iq[len(iq)-10_000:], 250_000); math.Abs(hz+20_500) < 1 {
			return
		}
	}
	t.Error("no samples at the new frequency after the retune")
}

// TestStreamRestartsARunTheBoardEnds: a run the board ends on its own is
// started again (and counted); one that keeps ending ends the stream with
// the reason.
func TestStreamRestartsARunTheBoardEnds(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz = 2_440_030_000
	d, ch := streamFake(t, b, Spec{}, 250_000, 2_440_000_000)
	collect(t, ch, 5_000)
	b.SetIQSEndOnOwn(1, 5)
	deadline := time.Now().Add(5 * time.Second)
	for d.StreamStats().Restarts == 0 && time.Now().Before(deadline) {
		collect(t, ch, 1_000)
	}
	if d.StreamStats().Restarts != 1 {
		t.Fatalf("restarts %d", d.StreamStats().Restarts)
	}
	collect(t, ch, 5_000) // still streaming

	b.SetIQSEndOnOwn(10, 2)
	deadline = time.Now().Add(10 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				if err := d.StreamErr(); err == nil || !strings.Contains(err.Error(), "keeps ending") {
					t.Errorf("StreamErr %v", err)
				}
				return
			}
		case <-time.After(time.Until(deadline)):
			t.Fatal("the stream did not end")
		}
	}
}

// TestStreamLostEndResynchronizes: a stop whose IQSEND never comes is
// recovered with SYNC, and the stream carries on.
func TestStreamLostEndResynchronizes(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz = 2_440_030_000
	d, ch := streamFake(t, b, Spec{}, 250_000, 2_440_000_000)
	collect(t, ch, 5_000)
	b.SetIQSNoEnd(1)
	if err := d.SetCenterFreqHz(2_440_010_000); err != nil {
		t.Fatal(err)
	}
	collect(t, ch, 20_000)
	if b.IQSRuns() != 2 {
		t.Errorf("%d runs", b.IQSRuns())
	}
}

// TestStreamOnlyOnAnS3OverUSB: a UART or a chip without IQS refuses a
// stream rate and keeps its burst rates; no chip but the S3 ever hears
// FOFS, and an S3 hears it once for bursts.
func TestStreamOnlyOnAnS3OverUSB(t *testing.T) {
	uart := espsdrtest.NewBoard(t)
	uart.Transport = "TRANSPORT UART 2000000"
	d := openFake(t, uart, Spec{})
	if err := d.SetSampleRate(250_000); err == nil || !strings.Contains(err.Error(), "native USB") {
		t.Errorf("S3 on a UART: %v", err)
	}

	c6 := espsdrtest.NewBoard(t)
	c6.Info = "C6SDR 6 burst 16380"
	c6.Version = `VERSION {"revision":"3ab3b65","build_date":"2026-11-16","build_timestamp":"2026-11-16T21:13:26Z","profile":"esp32c6"}`
	d = openFake(t, c6, Spec{})
	if err := d.SetSampleRate(250_000); err == nil || strings.Contains(err.Error(), "streams") {
		t.Errorf("C6: %v", err)
	}
	if err := d.SetCenterFreqHz(2_440_000_000); err != nil {
		t.Fatal(err)
	}
	for _, c := range c6.Commands() {
		if strings.HasPrefix(c, "FOFS") {
			t.Errorf("a C6 got %q", c)
		}
	}

	s3 := espsdrtest.NewBoard(t)
	d = openFake(t, s3, Spec{})
	for _, hz := range []uint64{2_440_000_000, 2_441_000_000} {
		if err := d.SetCenterFreqHz(hz); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, c := range s3.Commands() {
		if c == "FOFS 0" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("FOFS 0 sent %d times for bursts, want once (the board keeps it from an earlier program)", n)
	}
}

// TestStreamModeSwitchWhileStreaming: bursts and the stream are not
// swapped under a running StreamIQ; within the stream a rate change
// restarts the run at the new decimation.
func TestStreamModeSwitchWhileStreaming(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz = 2_440_010_000
	d, ch := streamFake(t, b, Spec{}, 250_000, 2_440_000_000)
	collect(t, ch, 5_000)
	if err := d.SetSampleRate(16_000_000); err == nil {
		t.Error("switched to bursts under a running stream")
	}
	if err := d.SetSampleRate(125_000); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.Commands(), "IQS 0 128 16 6 0 2") {
		t.Errorf("no restart at /128: %q", b.Commands())
	}
	collect(t, ch, 5_000)
}

// TestStreamCloseEndsIt: Close ends the stream, the channel closes and the
// lease goes back.
func TestStreamCloseEndsIt(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz = 2_440_010_000
	d, ch := streamFake(t, b, Spec{}, 250_000, 2_440_000_000)
	collect(t, ch, 5_000)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if c := b.Commands(); c[len(c)-1] != "RELEASE" {
		t.Errorf("last command %q, want RELEASE", c[len(c)-1])
	}
}
