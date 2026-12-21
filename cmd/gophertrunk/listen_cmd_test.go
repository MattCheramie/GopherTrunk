package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math"
	"math/cmplx"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/listen"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/voice/player"
)

// listenTestSDR is an SDR in front of one transmitter: a narrow-FM carrier at
// carrierHz carrying a 1 kHz tone at ±2.5 kHz of deviation. Like the air, the
// carrier stays where it is when the SDR is tuned, so where it sits in the
// stream follows the frequency the SDR was PROGRAMMED to: a fake that put it
// at a fixed place in the stream could not tell a command that tunes beside
// its channel from one that tunes onto it.
//
// The carrier stands 40 dB over a white noise floor. Without one, a decimator
// that leaves a 90 dB-down alias of the carrier in the wrong place still
// hands the FM discriminator a clean carrier, and it demodulates it: with no
// noise a receiver looking in the wrong place hears the tone anyway.
//
// It delivers as fast as it is read (the stream loop counts signal, not wall
// time), and only while it is streamed.
type listenTestSDR struct {
	rateHz    float64
	carrierHz float64
	// silent delivers nothing at all; endAfter closes the stream on its own
	// after that many chunks (0 = never).
	silent   bool
	endAfter int
	// hwRateHz, when set, is what ActualSampleRate reports: a device that
	// quantizes the rate it was asked for.
	hwRateHz uint32

	mu     sync.Mutex
	center uint32
	tunes  []uint32
	gains  []int
	ppms   []int
	bias   []bool
	rates  []uint32
}

func (f *listenTestSDR) Info() sdr.Info { return sdr.Info{Driver: "fake", Serial: "listen-cmd"} }
func (f *listenTestSDR) SetCenterFreq(hz uint32) error {
	f.mu.Lock()
	f.center, f.tunes = hz, append(f.tunes, hz)
	f.mu.Unlock()
	return nil
}
func (f *listenTestSDR) SetSampleRate(hz uint32) error {
	f.mu.Lock()
	f.rates = append(f.rates, hz)
	f.mu.Unlock()
	return nil
}
func (f *listenTestSDR) SetGain(g int) error {
	f.mu.Lock()
	f.gains = append(f.gains, g)
	f.mu.Unlock()
	return nil
}
func (f *listenTestSDR) SetPPM(p int) error {
	f.mu.Lock()
	f.ppms = append(f.ppms, p)
	f.mu.Unlock()
	return nil
}
func (f *listenTestSDR) SetBiasTee(on bool) error {
	f.mu.Lock()
	f.bias = append(f.bias, on)
	f.mu.Unlock()
	return nil
}
func (f *listenTestSDR) Close() error { return nil }

func (f *listenTestSDR) centerHz() uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.center
}

func (f *listenTestSDR) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	out := make(chan []complex64, 4)
	go func() {
		defer close(out)
		if f.silent {
			<-ctx.Done()
			return
		}
		const (
			toneHz = 1_000
			devHz  = 2_500
		)
		var phase float64
		var n int
		noise := rand.New(rand.NewSource(1483))
		for sent := 0; f.endAfter == 0 || sent < f.endAfter; sent++ {
			offHz := f.carrierHz - float64(f.centerHz())
			chunk := make([]complex64, 4096)
			for i := range chunk {
				inst := offHz + devHz*math.Cos(2*math.Pi*toneHz*float64(n)/f.rateHz)
				phase += 2 * math.Pi * inst / f.rateHz
				if phase > math.Pi {
					phase -= 2 * math.Pi
				} else if phase < -math.Pi {
					phase += 2 * math.Pi
				}
				chunk[i] = complex64(cmplx.Rect(0.3, phase) +
					complex(0.003*noise.NormFloat64(), 0.003*noise.NormFloat64()))
				n++
			}
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// quantizingListenSDR adds the ActualSampleRate extension.
type quantizingListenSDR struct{ *listenTestSDR }

func (q quantizingListenSDR) ActualSampleRate() (uint32, error) { return q.hwRateHz, nil }

// memSink keeps what it is given. hold, when set, makes the first Write wait
// for it to close; failWith makes every Write fail.
type memSink struct {
	mu       sync.Mutex
	pcm      []int16
	blocks   int
	hold     chan struct{}
	held     bool
	failWith error
}

func (m *memSink) Write(pcm []int16) error {
	if m.failWith != nil {
		return m.failWith
	}
	m.mu.Lock()
	first := m.hold != nil && !m.held
	m.held = true
	m.mu.Unlock()
	if first {
		<-m.hold
	}
	m.mu.Lock()
	m.pcm = append(m.pcm, pcm...)
	m.blocks++
	m.mu.Unlock()
	return nil
}
func (m *memSink) Close() error { return nil }

func (m *memSink) samples() []int16 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]int16(nil), m.pcm...)
}

// tailToneLevel is the level of the 1 kHz tone, as a fraction of full scale,
// over the last half second of pcm.
func tailToneLevel(t *testing.T, pcm []int16, rateHz uint32) float64 {
	t.Helper()
	n := int(rateHz) / 2
	if len(pcm) < n {
		t.Fatalf("only %d samples of audio, want at least %d", len(pcm), n)
	}
	return blockToneLevel(pcm[len(pcm)-n:], float64(rateHz))
}

func listenTestConfig(ses *listenCmdSession, seconds float64) listenCmdRunConfig {
	return listenCmdRunConfig{
		rateHz: ses.sdrRateHz, offsetHz: ses.offsetHz, audioRateHz: ses.audioRateHz,
		settle: 50 * time.Millisecond, stopAfter: time.Duration(seconds * float64(time.Second)),
		stall: listenTestWait,
	}
}

func TestParseListenCmdMode(t *testing.T) {
	for in, want := range map[string]listen.Mode{
		"fm": listen.ModeNFM, "NFM": listen.ModeNFM, "nbfm": listen.ModeNFM,
		"wbfm": listen.ModeWFM, "wfm": listen.ModeWFM,
		"am": listen.ModeAM, " usb ": listen.ModeUSB, "LSB": listen.ModeLSB,
	} {
		got, err := parseListenCmdMode(in)
		if err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "raw", "cw", "dsb"} {
		if _, err := parseListenCmdMode(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestListenCmdWantsWAV(t *testing.T) {
	for _, c := range []struct {
		format, out string
		want        bool
	}{
		{"", "", false}, {"", "-", false}, {"", "tower.wav", true}, {"", "TOWER.WAV", true},
		{"", "tower.raw", false}, {"wav", "-", true}, {"raw", "tower.wav", false}, {"s16le", "x", false},
	} {
		got, err := listenCmdWantsWAV(c.format, c.out)
		if err != nil || got != c.want {
			t.Errorf("format %q out %q = %v, %v; want %v", c.format, c.out, got, err, c.want)
		}
	}
	if _, err := listenCmdWantsWAV("mp3", "x"); err == nil {
		t.Error("-format mp3 accepted")
	}
}

// The tuner is put beside the wanted frequency whenever the stream has room:
// far enough that its DC line is clear of the channel, near enough that the
// whole channel is still inside the span the receiver accepts.
func TestListenCmdAutoOffsetKeepsTheChannelInSpanAndOffTheDCLine(t *testing.T) {
	rates := []float64{250_000, 480_000, 960_000, 1_024_000, 1_200_000, 2_048_000, 2_400_000,
		3_000_000, 3_200_000, 4_800_000, 6_000_000, 10_000_000}
	for _, m := range listen.Modes() {
		half := listenCmdChannelHalfHz(m)
		for _, rate := range rates {
			off := listenCmdAutoOffsetHz(rate, m)
			if off == 0 {
				continue
			}
			if off < half+listenCmdDCGuardHz {
				t.Errorf("%s at %.0f S/s: offset %.0f Hz leaves the DC line %.0f Hz from the channel's edge",
					m, rate, off, off-half)
			}
			if !listen.InSpan(off+half, rate) {
				t.Errorf("%s at %.0f S/s: offset %.0f Hz puts the channel's far edge outside the span", m, rate, off)
			}
		}
	}
	// Narrow modes take the scanner's clip-safe offset as it is.
	if got, want := listenCmdAutoOffsetHz(2_400_000, listen.ModeNFM), pickClipSafeLOOffsetHz(2_400_000); got != want || got == 0 {
		t.Errorf("narrow FM at 2.4 MS/s: offset %.0f Hz, want the clip-safe %.0f", got, want)
	}
	// Every mode gets an offset at the default rate.
	for _, m := range listen.Modes() {
		if listenCmdAutoOffsetHz(2_400_000, m) == 0 {
			t.Errorf("%s at 2.4 MS/s tunes onto the channel", m)
		}
	}
	// Broadcast FM on a stream too slow for the scanner's offset: pulled in,
	// not dropped.
	if off := listenCmdAutoOffsetHz(1_024_000, listen.ModeWFM); off <= 0 || off > listen.SpanFraction*1_024_000-130_000 {
		t.Errorf("broadcast FM at 1.024 MS/s: offset %.0f Hz", off)
	}
	// No room at all: tune onto the channel.
	for _, m := range listen.Modes() {
		if off := listenCmdAutoOffsetHz(250_000, m); off != 0 {
			t.Errorf("%s at 250 kS/s: offset %.0f Hz, want 0", m, off)
		}
	}
}

func TestListenCmdOffsetFlag(t *testing.T) {
	const rate = 2_400_000
	for in, want := range map[string]float64{
		"0": 0, "250k": 250_000, "+250k": 250_000, "-250k": -250_000, "0.5M": 500_000, "300000": 300_000,
	} {
		got, err := listenCmdOffsetHz(in, rate, listen.ModeNFM)
		if err != nil || got != want {
			t.Errorf("-offset %q = %.0f, %v; want %.0f", in, got, err, want)
		}
	}
	if got, _ := listenCmdOffsetHz("auto", rate, listen.ModeNFM); got != listenCmdAutoOffsetHz(rate, listen.ModeNFM) {
		t.Errorf("-offset auto = %.0f", got)
	}
	// 1.2 MHz is past the edge of what a 2.4 MS/s stream carries.
	for _, bad := range []string{"1.2M", "-1.2M", "near", "--5k"} {
		if _, err := listenCmdOffsetHz(bad, rate, listen.ModeNFM); err == nil {
			t.Errorf("-offset %q accepted", bad)
		}
	}
	// The same offset fits narrow FM and not the 260 kHz a broadcast
	// station takes.
	if _, err := listenCmdOffsetHz("1.05M", rate, listen.ModeNFM); err != nil {
		t.Errorf("narrow FM at 1.05 MHz offset refused: %v", err)
	}
	if _, err := listenCmdOffsetHz("1.05M", rate, listen.ModeWFM); err == nil {
		t.Error("broadcast FM at 1.05 MHz offset accepted")
	}
}

func TestListenCmdTunerHz(t *testing.T) {
	if hz, err := listenCmdTunerHz(446_030_000, 518_000); err != nil || hz != 445_512_000 {
		t.Errorf("tuner = %d, %v", hz, err)
	}
	if hz, err := listenCmdTunerHz(446_030_000, -518_000); err != nil || hz != 446_548_000 {
		t.Errorf("tuner above = %d, %v", hz, err)
	}
	// 5 GHz is a tuner frequency now (a driver that cannot reach it says so
	// when it is tuned); what no SDR tunes is refused here.
	for _, f := range []float64{100_000, 2e12} {
		if _, err := listenCmdTunerHz(f, 518_000); err == nil {
			t.Errorf("%.0f Hz accepted", f)
		}
	}
}

// prepareListenCmd programs the SDR: the rate, then the tuner BESIDE the
// wanted frequency, with the receiver told where the frequency sits.
func TestPrepareListenCmdTunesBesideTheChannel(t *testing.T) {
	dev := &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000}
	var notes bytes.Buffer
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: 446_030_000, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: 960_000,
		offset: "auto", gainTenthDB: 280, ppm: 3, biasTee: true,
	}, &notes)
	if err != nil {
		t.Fatal(err)
	}
	if ses.offsetHz <= 0 {
		t.Fatalf("offset %.0f Hz: the tuner sits on the channel", ses.offsetHz)
	}
	if want := uint32(446_030_000 - ses.offsetHz); ses.tunerHz != uint64(want) || dev.centerHz() != want {
		t.Fatalf("tuner at %d Hz (device at %d), want %d", ses.tunerHz, dev.centerHz(), want)
	}
	if ses.sdrRateHz != 960_000 || ses.audioRateHz != 16_000 || ses.rs != nil {
		t.Fatalf("session %+v", ses)
	}
	if len(dev.rates) != 1 || dev.rates[0] != 960_000 || len(dev.gains) != 1 || dev.gains[0] != 280 ||
		len(dev.ppms) != 1 || dev.ppms[0] != 3 || len(dev.bias) != 1 || !dev.bias[0] {
		t.Fatalf("device was programmed rates=%v gains=%v ppms=%v bias=%v", dev.rates, dev.gains, dev.ppms, dev.bias)
	}
	if notes.Len() != 0 {
		t.Fatalf("unexpected note: %s", notes.String())
	}
}

func TestPrepareListenCmdRefusals(t *testing.T) {
	base := listenCmdOptions{freqHz: 96_300_000, mode: listen.ModeWFM, deemphUs: 50, sdrRateHz: 2_400_000, offset: "auto", gainTenthDB: -1}
	for name, change := range map[string]func(*listenCmdOptions){
		"broadcast FM on a stream too narrow for it": func(o *listenCmdOptions) { o.sdrRateHz = 100_000 },
		"an offset outside the stream":               func(o *listenCmdOptions) { o.offset = "1.2M" },
		"an audio rate no simple ratio reaches":      func(o *listenCmdOptions) { o.audioRateHz = 12_345 },
		"a frequency the tuner cannot be put beside": func(o *listenCmdOptions) { o.freqHz = 200_000 },
	} {
		o := base
		change(&o)
		dev := &listenTestSDR{rateHz: float64(o.sdrRateHz)}
		_, err := prepareListenCmd(dev, o, io.Discard)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !errors.As(err, new(listenCmdUsageError)) {
			t.Errorf("%s: %v is not a usage error", name, err)
		}
		if len(dev.tunes) != 0 {
			t.Errorf("%s: the SDR was tuned anyway (%v)", name, dev.tunes)
		}
	}
}

// A device that quantizes its sample rate: the receiver is built for the
// rate the hardware delivers, and the operator is told.
func TestPrepareListenCmdUsesTheRateTheHardwareDelivers(t *testing.T) {
	dev := quantizingListenSDR{&listenTestSDR{rateHz: 2_500_000, hwRateHz: 2_500_000}}
	var notes bytes.Buffer
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: 446_030_000, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: 2_400_000, offset: "auto", gainTenthDB: -1,
	}, &notes)
	if err != nil {
		t.Fatal(err)
	}
	if ses.sdrRateHz != 2_500_000 {
		t.Fatalf("receiver built for %d S/s, want the hardware's 2500000", ses.sdrRateHz)
	}
	if !strings.Contains(notes.String(), "2500000") {
		t.Fatalf("no note about the quantized rate: %q", notes.String())
	}
}

// The whole receive path with the tuner beside the channel: the transmitter's
// 1 kHz tone comes out at the level its deviation calls for, and -e is that
// much audio exactly. Told the channel is at the tuner's centre instead, the
// same stream gives no tone: the offset is what finds the signal.
func TestListenCmdStreamPlaysTheToneBesideTheTuner(t *testing.T) {
	const seconds = 1.5
	run := func(forget bool) ([]int16, listenCmdStats) {
		dev := &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000}
		ses, err := prepareListenCmd(dev, listenCmdOptions{
			freqHz: 446_030_000, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: 960_000, offset: "auto", gainTenthDB: -1,
		}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		cfg := listenTestConfig(ses, seconds)
		if forget {
			cfg.offsetHz = 0
		}
		sink := &memSink{}
		st, err := listenCmdStream(context.Background(), dev, ses.rx, ses.rs, cfg, sink)
		if err != nil {
			t.Fatal(err)
		}
		return sink.samples(), st
	}

	pcm, st := run(false)
	if want := int(seconds * 16_000); len(pcm) < want-2 || len(pcm) > want+2 {
		t.Fatalf("%d samples of audio for -e %.1f at 16 kHz, want %d", len(pcm), seconds, want)
	}
	if st.audioSamples != uint64(len(pcm)) || st.droppedBlocks != 0 {
		t.Fatalf("stats %+v for %d samples written", st, len(pcm))
	}
	// ±2.5 kHz is half of narrow FM's ±5 kHz reference: half of 0.7.
	if level := tailToneLevel(t, pcm, 16_000); level < 0.30 || level > 0.40 {
		t.Fatalf("1 kHz tone at %.3f of full scale, want about 0.35", level)
	}

	pcm, _ = run(true)
	if level := tailToneLevel(t, pcm, 16_000); level > 0.1 {
		t.Fatalf("with the offset left out the tone is still there at %.3f: the test cannot see the offset", level)
	}
}

// -r: the audio comes out at the rate asked for, with the tone at the same
// pitch and level.
func TestListenCmdStreamResamples(t *testing.T) {
	for _, rate := range []uint32{48_000, 22_050, 8_000} {
		dev := &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000}
		ses, err := prepareListenCmd(dev, listenCmdOptions{
			freqHz: 446_030_000, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: 960_000, offset: "auto",
			gainTenthDB: -1, audioRateHz: rate,
		}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if ses.audioRateHz != rate || ses.rs == nil {
			t.Fatalf("-r %d: session audio rate %d, resampler %v", rate, ses.audioRateHz, ses.rs != nil)
		}
		sink := &memSink{}
		if _, err := listenCmdStream(context.Background(), dev, ses.rx, ses.rs, listenTestConfig(ses, 2), sink); err != nil {
			t.Fatal(err)
		}
		pcm := sink.samples()
		if want := 2 * int(rate); len(pcm) < want-8 || len(pcm) > want+8 {
			t.Errorf("-r %d: %d samples for 2 s, want %d", rate, len(pcm), want)
		}
		// A tone measured at the wrong rate would not be at 1 kHz.
		n := int(rate) / 2
		tail := pcm[len(pcm)-n:]
		var acc complex128
		for i, s := range tail {
			acc += complex(float64(s), 0) * cmplx.Rect(1, -2*math.Pi*1_000*float64(i)/float64(rate))
		}
		if level := 2 * cmplx.Abs(acc) / float64(n) / 32768; level < 0.30 || level > 0.40 {
			t.Errorf("-r %d: 1 kHz tone at %.3f of full scale, want about 0.35", rate, level)
		}
	}
	// The receiver's own rate needs no resampler.
	dev := &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000}
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: 446_030_000, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: 960_000, offset: "auto",
		gainTenthDB: -1, audioRateHz: 16_000,
	}, io.Discard)
	if err != nil || ses.rs != nil {
		t.Fatalf("-r 16000 on a 16 kHz mode: resampler %v, err %v", ses != nil && ses.rs != nil, err)
	}
}

// The demodulator never waits for the output. An output that stops taking
// audio costs audio, counted; it does not stop the SDR being read (which
// would make the driver shed IQ and, on a pipe that never drains, hang the
// command).
func TestListenCmdStreamNeverWaitsForTheOutput(t *testing.T) {
	dev := &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000}
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: 446_030_000, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: 960_000, offset: "auto", gainTenthDB: -1,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	sink := &memSink{hold: make(chan struct{})}
	const seconds = 4
	type result struct {
		st  listenCmdStats
		err error
	}
	done := make(chan result, 1)
	go func() {
		st, err := listenCmdStream(context.Background(), dev, ses.rx, ses.rs, listenTestConfig(ses, seconds), sink)
		done <- result{st, err}
	}()
	// The stream reaches its end with the output stuck on its first block,
	// then waits (bounded) for the output; let the output go once the SDR
	// side is finished, which is when the stream stops reading the device.
	var res result
	select {
	case res = <-done:
	case <-time.After(listenTestWait):
		close(sink.hold)
		t.Fatal("the stream did not finish while its output was stuck")
	}
	close(sink.hold)
	if res.err != nil {
		t.Fatal(res.err)
	}
	total := uint64(seconds / listenCmdBlock.Seconds())
	queue := uint64(listenCmdQueue / listenCmdBlock)
	if res.st.droppedBlocks < total-queue-2 || res.st.droppedBlocks > total {
		t.Fatalf("%d of %d blocks dropped with a queue of %d and a stuck output", res.st.droppedBlocks, total, queue)
	}
}

// Closing the player a pipe feeds: the write fails, and the command stops
// with the reason instead of demodulating into nothing.
func TestListenCmdStreamStopsWhenTheReaderGoesAway(t *testing.T) {
	dev := &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000}
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: 446_030_000, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: 960_000, offset: "auto", gainTenthDB: -1,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	sink := &memSink{failWith: &os.PathError{Op: "write", Path: "/dev/stdout", Err: syscall.EPIPE}}
	cfg := listenTestConfig(ses, 0) // no -e: only the failed write can end it
	errc := make(chan error, 1)
	go func() {
		_, err := listenCmdStream(context.Background(), dev, ses.rx, ses.rs, cfg, sink)
		errc <- err
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, errListenCmdReaderGone) {
			t.Fatalf("err = %v, want the reader-gone error", err)
		}
	case <-time.After(listenTestWait):
		t.Fatal("the stream kept running after its output failed")
	}

	// Any other write error is reported as it is.
	if err := listenCmdWriteError(errors.New("disk full")); errors.Is(err, errListenCmdReaderGone) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("write error reported as %v", err)
	}
}

// An SDR that is open and delivers nothing (a stream that stalled without
// closing) ends the command with an error instead of silence for ever.
func TestListenCmdStreamReportsAStalledSDR(t *testing.T) {
	dev := &listenTestSDR{rateHz: 960_000, silent: true}
	rx, err := listen.New(listen.Options{SampleRateHz: 960_000, Mode: listen.ModeNFM})
	if err != nil {
		t.Fatal(err)
	}
	_, err = listenCmdStream(context.Background(), dev, rx, nil, listenCmdRunConfig{
		rateHz: 960_000, audioRateHz: 16_000, stall: 150 * time.Millisecond,
	}, &memSink{})
	if err == nil || !strings.Contains(err.Error(), "no IQ") {
		t.Fatalf("err = %v, want the no-IQ error", err)
	}
}

// A stream that closes on its own (the dongle was unplugged, the rtl_tcp
// server hung up) is an error; one that closes because the command was
// stopped is not.
func TestListenCmdStreamEndAndCancel(t *testing.T) {
	rx, err := listen.New(listen.Options{SampleRateHz: 960_000, Mode: listen.ModeNFM})
	if err != nil {
		t.Fatal(err)
	}
	cfg := listenCmdRunConfig{rateHz: 960_000, audioRateHz: 16_000, stall: listenTestWait}

	dev := &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000, endAfter: 40}
	sink := &memSink{}
	_, err = listenCmdStream(context.Background(), dev, rx, nil, cfg, sink)
	if !errors.Is(err, errListenCmdStreamEnded) {
		t.Fatalf("err = %v, want the stream-ended error", err)
	}
	// What was demodulated before the end was written, the part block too.
	if want := 40 * 4096 / 60; len(sink.samples()) < want-2 || len(sink.samples()) > want+2 {
		t.Fatalf("%d samples written before the stream ended, want %d", len(sink.samples()), want)
	}

	ctx, cancel := context.WithCancel(context.Background())
	sink = &memSink{}
	errc := make(chan error, 1)
	go func() {
		_, err := listenCmdStream(ctx, &listenTestSDR{rateHz: 960_000, carrierHz: 446_030_000}, rx, nil, cfg, sink)
		errc <- err
	}()
	waitUntil(t, "audio from the stream", func() bool { return len(sink.samples()) > 0 })
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(listenTestWait):
		t.Fatal("the stream did not stop when it was cancelled")
	}
}

func TestListenCmdPCMSinkWritesRawAndWAV(t *testing.T) {
	dir := t.TempDir()
	samples := []int16{0, 1, -1, 258, math.MaxInt16, math.MinInt16}
	body := []byte{0, 0, 1, 0, 0xFF, 0xFF, 2, 1, 0xFF, 0x7F, 0, 0x80}

	// Bare samples: little-endian, nothing else.
	raw := filepath.Join(dir, "a.raw")
	sink, where, err := openListenCmdSink(raw, false, 16_000, 0.8, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(where, "a.raw") {
		t.Errorf("banner text %q does not name the file", where)
	}
	if err := sink.Write(samples); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(raw); !bytes.Equal(got, body) {
		t.Fatalf("raw file = % x, want % x", got, body)
	}

	// A WAV file: its header carries the real sizes once it is closed.
	wav := filepath.Join(dir, "a.wav")
	sink, _, err = openListenCmdSink(wav, true, 32_000, 0.8, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	_ = sink.Write(samples[:3])
	_ = sink.Write(samples[3:])
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(wav)
	if len(got) != 44+len(body) || !bytes.Equal(got[44:], body) {
		t.Fatalf("WAV file is %d bytes, body % x", len(got), got[min(44, len(got)):])
	}
	le := binary.LittleEndian
	if string(got[0:4]) != "RIFF" || string(got[8:16]) != "WAVEfmt " || string(got[36:40]) != "data" ||
		le.Uint32(got[4:]) != uint32(36+len(body)) || le.Uint32(got[40:]) != uint32(len(body)) ||
		le.Uint16(got[20:]) != 1 || le.Uint16(got[22:]) != 1 || le.Uint32(got[24:]) != 32_000 ||
		le.Uint32(got[28:]) != 64_000 || le.Uint16(got[32:]) != 2 || le.Uint16(got[34:]) != 16 {
		t.Fatalf("WAV header % x", got[:44])
	}

	// A WAV stream to a pipe cannot be corrected afterwards: its header
	// says "as long as it lasts", and every block is flushed at once.
	var pipe bytes.Buffer
	stream, err := newListenCmdPCMSink(&pipe, nil, true, true, 16_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Write(samples); err != nil {
		t.Fatal(err)
	}
	if pipe.Len() != 44+len(body) {
		t.Fatalf("%d bytes reached the pipe before Close, want %d: a live output must not sit in a buffer", pipe.Len(), 44+len(body))
	}
	if le.Uint32(pipe.Bytes()[40:]) != listenCmdWAVStreamBytes {
		t.Fatalf("stream header data size %#x", le.Uint32(pipe.Bytes()[40:]))
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
}

// loopbackAudio is an audio device that keeps what is played on it.
type loopbackAudio struct {
	mu  sync.Mutex
	pcm []int16
}

func (l *loopbackAudio) Write(s []int16) error {
	l.mu.Lock()
	l.pcm = append(l.pcm, s...)
	l.mu.Unlock()
	return nil
}
func (l *loopbackAudio) Close() error { return nil }
func (l *loopbackAudio) played() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.pcm)
}

// With no -out the audio goes to the computer's audio output, at the rate
// the session produces. Where there is none (a headless box, a build without
// an audio backend) the command says how to get the audio out instead of
// playing into nothing.
func TestOpenListenCmdSinkPlaysOrSaysWhyNot(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	orig := listenCmdNewPlayer
	t.Cleanup(func() { listenCmdNewPlayer = orig })

	dev := &loopbackAudio{}
	var askedRate uint32
	listenCmdNewPlayer = func(rateHz uint32, volume float32, log *slog.Logger) (*player.Player, error) {
		askedRate = rateHz
		return player.NewWithBackend(dev, player.Config{SampleRate: rateHz, Volume: volume}, log)
	}
	sink, where, err := openListenCmdSink("", false, 32_000, 1, log)
	if err != nil {
		t.Fatal(err)
	}
	if askedRate != 32_000 || !strings.Contains(where, "audio output") {
		t.Fatalf("player opened at %d Hz, banner %q", askedRate, where)
	}
	if err := sink.Write(make([]int16, 640)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the block to reach the audio device", func() bool { return dev.played() == 640 })
	// The closing line reads what the output dropped through this.
	if d, ok := sink.(interface{ droppedSamples() uint64 }); !ok || d.droppedSamples() != 0 {
		t.Fatalf("the audio-output sink reports its drops: %v", ok)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}

	// No device: player.New hands back a player that drops everything.
	listenCmdNewPlayer = func(rateHz uint32, volume float32, log *slog.Logger) (*player.Player, error) {
		return player.New(player.Config{Enabled: false, SampleRate: rateHz}, log)
	}
	_, _, err = openListenCmdSink("", false, 16_000, 0.8, log)
	if err == nil {
		t.Fatal("a player with no audio device was accepted: the command would play into nothing")
	}
	for _, want := range []string{"-out file.wav", "-out -", "16000"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not mention %q: %v", want, err)
		}
	}

	if _, _, err := openListenCmdSink("", false, 16_000, 0, log); err == nil {
		t.Error("-volume 0 accepted")
	}
}

func TestListenCmdBannerAndSummary(t *testing.T) {
	b := listenCmdBanner("rtlsdr[00000001]", 446_030_000, listen.ModeNFM, 445_512_000, 518_000, 2_400_000, 16_000, "stdout as raw samples")
	for _, want := range []string{"446.0300 MHz nfm", "445.5120 MHz", "518 kHz below", "16000 Hz", "no squelch"} {
		if !strings.Contains(b, want) {
			t.Errorf("banner lacks %q:\n%s", want, b)
		}
	}
	if b := listenCmdBanner("x", 446_030_000, listen.ModeNFM, 446_030_000, 0, 250_000, 16_000, "y"); !strings.Contains(b, "on the channel itself") {
		t.Errorf("banner for an on-channel tuner:\n%s", b)
	}
	s := listenCmdSummary(listenCmdStats{audioSamples: 160_000, droppedBlocks: 25, elapsed: 10500 * time.Millisecond}, 16_000, 7)
	for _, want := range []string{"10.5s", "10.0 s of audio", "0.5 s more dropped", "dropped 7 IQ chunks", "-rate"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	if s := listenCmdSummary(listenCmdStats{audioSamples: 16_000, elapsed: time.Second}, 16_000, 0); strings.Contains(s, "dropped") {
		t.Errorf("a clean run's summary mentions drops:\n%s", s)
	}
	// What the audio output took and then dropped itself was not heard.
	s = listenCmdSummary(listenCmdStats{audioSamples: 160_000, sinkDroppedSamples: 16_000, elapsed: 10 * time.Second}, 16_000, 0)
	for _, want := range []string{"9.0 s of audio", "1.0 s more dropped"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
}

// End to end over the network path the #1483 reporter uses: the real rtl_tcp
// driver against a server in front of an FM transmitter, the command's own
// set-up, and a WAV file. The server must be tuned BESIDE the transmitter,
// and the file must hold its tone.
func TestListenCommandOverRTLTCP(t *testing.T) {
	const (
		rate      = 480_000
		carrierHz = 446_030_000
	)
	srv := newFakeRTLTCP(t, carrierHz)
	srv.setFM(1_000, 2_500)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, _, err := openPowerDevice(srv.ln.Addr().String(), "", "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()

	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: carrierHz, mode: listen.ModeNFM, deemphUs: 50, sdrRateHz: rate, offset: "auto", gainTenthDB: -1,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if ses.offsetHz <= 0 {
		t.Fatalf("offset %.0f Hz at %d S/s: nothing to test", ses.offsetHz, rate)
	}
	path := filepath.Join(t.TempDir(), "pmr.wav")
	sink, _, err := openListenCmdSink(path, true, ses.audioRateHz, 0.8, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), listenTestWait)
	defer cancel()
	cfg := listenTestConfig(ses, 1.5)
	cfg.settle = powerSettleRTLTCP
	st, err := listenCmdStream(ctx, dev, ses.rx, ses.rs, cfg, sink)
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}

	tunes := srv.tuned()
	if want := uint32(carrierHz - ses.offsetHz); len(tunes) == 0 || tunes[len(tunes)-1] != want {
		t.Fatalf("the server was tuned to %v, want it left at %d Hz (%.0f Hz below the transmitter)", tunes, want, ses.offsetHz)
	}
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if rateInFile := binary.LittleEndian.Uint32(file[24:]); rateInFile != 16_000 {
		t.Fatalf("WAV rate %d", rateInFile)
	}
	if size := binary.LittleEndian.Uint32(file[40:]); int(size) != len(file)-44 || uint64(size) != 2*st.audioSamples {
		t.Fatalf("WAV data size %d for a %d-byte file and %d samples written", size, len(file), st.audioSamples)
	}
	pcm := make([]int16, (len(file)-44)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(file[44+2*i:]))
	}
	if want := 24_000; len(pcm) < want-2 || len(pcm) > want+2 {
		t.Fatalf("%d samples in the file for 1.5 s at 16 kHz, want %d", len(pcm), want)
	}
	if level := tailToneLevel(t, pcm, 16_000); level < 0.30 || level > 0.40 {
		t.Fatalf("1 kHz tone at %.3f of full scale in the file, want about 0.35", level)
	}
}
