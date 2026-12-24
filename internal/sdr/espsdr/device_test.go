package espsdr

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"math/cmplx"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

var fastTiming = timing{
	bridgePulse:  time.Millisecond,
	s2Restart:    time.Millisecond,
	jtagRestart:  time.Millisecond,
	syncWait:     150 * time.Millisecond,
	syncAttempts: 3,
}

// withBoard routes openPort and identifyPort to b for one test, with the
// port reporting kind.
func withBoard(t *testing.T, b *espsdrtest.Board, kind serialport.Kind) {
	t.Helper()
	oldOpen, oldID, oldTiming := openPort, identifyPort, defaultTiming
	openPort = func(name string, baud int) (Port, error) { return b.Open(name, baud) }
	identifyPort = func(name string) serialport.Info { return serialport.Info{Name: name, Kind: kind} }
	defaultTiming = fastTiming
	t.Cleanup(func() { openPort, identifyPort, defaultTiming = oldOpen, oldID, oldTiming })
}

func openFake(t *testing.T, b *espsdrtest.Board, spec Spec) *Device {
	t.Helper()
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	if spec.Port == "" {
		spec.Port = "/dev/ttyACM9"
	}
	d, err := Open(spec, quiet)
	if err != nil {
		t.Fatal(err)
	}
	d.c.idle = 100 * time.Millisecond
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func nextBurst(t *testing.T, ch <-chan []complex64) []complex64 {
	t.Helper()
	select {
	case iq, ok := <-ch:
		if !ok {
			t.Fatal("stream closed")
		}
		return iq
	case <-time.After(5 * time.Second):
		t.Fatal("no burst")
	}
	return nil
}

// toneAt measures the burst's power at freq (cycles per sample) relative to
// its total.
func toneAt(iq []complex64, freq float64) float64 {
	var acc complex128
	var total float64
	for j, s := range iq {
		acc += complex128(s) * cmplx.Exp(complex(0, -2*math.Pi*freq*float64(j)))
		total += real(complex128(s) * cmplx.Conj(complex128(s)))
	}
	return real(acc*cmplx.Conj(acc)) / float64(len(iq)) / total
}

// The board answers INFO, CAPS, TRANSPORT?, RANGE?, LIMITS?, GAIN?,
// VERSION? and (since it offers GPIO outputs) GPIO?, and Open sets the
// default rate (16 MS/s on an S3) with the narrowest analog bandwidth
// above it.
func TestOpenNegotiates(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	board := d.Board()
	if board.Identity.Chip() != "ESP32-S3" || board.RangeHiMHz != 6000 || !board.HasVersion || !board.HasTransport || board.Transport.UART {
		t.Fatalf("board = %+v", board)
	}
	if r, _ := d.ActualSampleRate(); r != 16_000_000 {
		t.Fatalf("default rate %d", r)
	}
	if d.BurstSamples() != 8192 || d.Bits() != 10 {
		t.Fatalf("burst %d samples at %d bits; want 8192 at 10", d.BurstSamples(), d.Bits())
	}
	want := []string{"INFO", "CAPS", "TRANSPORT?", "RANGE?", "LIMITS?", "GAIN?", "VERSION?", "GPIO?", "BANDWIDTH 16"}
	got := slices.DeleteFunc(b.Commands(), func(s string) bool { return strings.HasPrefix(s, "SYNC ") })
	if !slices.Equal(got, want) {
		t.Fatalf("commands = %q, want %q", got, want)
	}
	if lo, hi := d.FreqRange(); lo != 100_000_000 || hi != math.MaxUint32 {
		t.Fatalf("FreqRange = %d, %d", lo, hi)
	}
	if d.Info().Driver != DriverName || d.Info().Serial != "espsdr:ttyACM9" {
		t.Fatalf("info = %+v", d.Info())
	}
	var _ sdr.Device = d
	var _ sdr.FreqRanger = d
	var _ sdr.StreamEnder = d
}

func TestOpenRefusesOldFirmware(t *testing.T) {
	for name, version := range map[string]string{
		"before the fixes": `VERSION {"revision":"10f9b3c","build_date":"2026-10-06","build_timestamp":"2026-10-06T20:06:11Z","profile":"esp32s3"}`,
		"no VERSION?":      "",
		"unreadable time":  `VERSION {"revision":"x","build_date":"","build_timestamp":"soon","profile":"esp32s3"}`,
	} {
		t.Run(name, func(t *testing.T) {
			b := espsdrtest.NewBoard(t)
			b.Version = version
			withBoard(t, b, serialport.KindUSBSerialJTAG)
			_, err := Open(Spec{Port: "/dev/ttyACM9"}, quiet)
			if err == nil || !strings.Contains(err.Error(), "2026-11-14") {
				t.Fatalf("Open = %v, want a refusal naming the minimum build", err)
			}
			d, err := Open(Spec{Port: "/dev/ttyACM9", AllowOldFirmware: true}, quiet)
			if err != nil {
				t.Fatalf("Open with AllowOldFirmware: %v", err)
			}
			if ok, _ := d.Board().FirmwareCurrent(); ok {
				t.Fatal("FirmwareCurrent says current")
			}
			_ = d.Close()
		})
	}
}

func TestOpenRefusesOtherFirmware(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Info = "widscan58|1.4|C3"
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	_, err := Open(Spec{Port: "/dev/ttyACM9"}, quiet)
	if !errors.Is(err, ErrNotStock) || !strings.Contains(err.Error(), "widscan58") {
		t.Fatalf("Open = %v, want ErrNotStock naming widscan58", err)
	}
	// It asked INFO and nothing past it.
	got := slices.DeleteFunc(b.Commands(), func(s string) bool { return strings.HasPrefix(s, "SYNC ") })
	if !slices.Equal(got, []string{"INFO"}) {
		t.Fatalf("commands = %q", got)
	}
}

// A tone 300 kHz above 2440 MHz comes out at DC once tuned to 2440.3 MHz:
// FREQ takes whole MHz and the host mixes the rest. It also pins the sign
// of Q: with Q left negated the tone would land at −600 kHz.
func TestStreamTunesBetweenMHz(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	if err := d.SetCenterFreq(2_440_300_000); err != nil {
		t.Fatal(err)
	}
	ch, err := d.StreamIQ(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	iq := nextBurst(t, ch)
	if len(iq) != 8192 {
		t.Fatalf("burst of %d samples", len(iq))
	}
	if p := toneAt(iq, 0); p < 0.95 {
		t.Fatalf("power at DC = %.3f of the burst, want the tone there", p)
	}
	if p := toneAt(iq, -600e3/16e6); p > 0.01 {
		t.Fatalf("tone found at −600 kHz (%.3f): Q has the wrong sign", p)
	}
	if !slices.Contains(b.Commands(), "FREQ 2440") {
		t.Fatalf("commands = %q, want FREQ 2440", b.Commands())
	}
}

// The DC offset the receiver adds at its LO is removed, so it does not show
// at −300 kHz after the residual mix.
func TestStreamRemovesDC(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneAmp = 0
	b.DC = complex(0.3, 0.2)
	d := openFake(t, b, Spec{})
	if err := d.SetCenterFreq(2_440_300_000); err != nil {
		t.Fatal(err)
	}
	ch, err := d.StreamIQ(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	iq := nextBurst(t, ch)
	var peak float64
	for _, s := range iq {
		peak = max(peak, cmplx.Abs(complex128(s)))
	}
	if peak > 2.0/512 {
		t.Fatalf("a constant offset leaves samples up to %.4f, want under 2 LSB", peak)
	}
}

// With the crystal 15 ppm fast and SetPPM(15), the tone lands at DC again.
func TestPPMCorrectsTuning(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.PPM = 15
	b.ToneHz = 2_440_000_000
	d := openFake(t, b, Spec{})
	if err := d.SetCenterFreq(2_440_000_000); err != nil {
		t.Fatal(err)
	}
	ch, err := d.StreamIQ(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if p := toneAt(nextBurst(t, ch), 0); p > 0.1 {
		t.Fatalf("without SetPPM the tone is at DC (%.3f); the fake has no crystal error", p)
	}
	if err := d.SetPPM(15); err != nil {
		t.Fatal(err)
	}
	for range burstDepth + 1 { // bursts queued before SetPPM are not the corrected ones
		select {
		case <-ch:
		case <-time.After(50 * time.Millisecond):
		}
	}
	if p := toneAt(nextBurst(t, ch), 0); p < 0.95 {
		t.Fatalf("after SetPPM(15) power at DC = %.3f", p)
	}
}

func TestBandwidthFollowsRate(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	for _, r := range []uint32{40_000_000, 80_000_000, 16_000_000} {
		if err := d.SetSampleRate(r); err != nil {
			t.Fatal(err)
		}
	}
	var bw []string
	for _, c := range b.Commands() {
		if strings.HasPrefix(c, "BANDWIDTH") {
			bw = append(bw, c)
		}
	}
	if want := []string{"BANDWIDTH 16", "BANDWIDTH 40", "BANDWIDTH 0", "BANDWIDTH 16"}; !slices.Equal(bw, want) {
		t.Fatalf("bandwidth commands %q, want %q", bw, want)
	}
	err := d.SetSampleRate(2_400_000)
	if err == nil || !strings.Contains(err.Error(), "80 MS/s, 40 MS/s, 16 MS/s") {
		t.Fatalf("SetSampleRate(2.4 MS/s) = %v, want the rates it has", err)
	}
}

func TestGainIsAnIndex(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	if err := d.SetGain(400); err != nil {
		t.Fatal(err)
	}
	if err := d.SetGain(-1); err != nil {
		t.Fatal(err)
	}
	if err := d.SetGain(900); err == nil || !strings.Contains(err.Error(), "0 to 82") {
		t.Fatalf("SetGain(900) = %v, want a refusal naming the range", err)
	}
	var gains []string
	for _, c := range b.Commands() {
		if strings.HasPrefix(c, "GAIN ") {
			gains = append(gains, c)
		}
	}
	if want := []string{"GAIN MANUAL 40", "GAIN HARDWARE"}; !slices.Equal(gains, want) {
		t.Fatalf("gain commands %q, want %q", gains, want)
	}
}

// A transfer whose CRC fails, or which stalls halfway, is recovered with a
// SYNC and a new capture; the consumer only sees good bursts.
func TestDamagedTransfersRecover(t *testing.T) {
	for name, setup := range map[string]func(*espsdrtest.Board){
		"crc":   func(b *espsdrtest.Board) { b.SetCorruptCRC(1) },
		"stall": func(b *espsdrtest.Board) { b.SetStallPayload(1) },
	} {
		t.Run(name, func(t *testing.T) {
			b := espsdrtest.NewBoard(t)
			d := openFake(t, b, Spec{})
			if err := d.SetCenterFreq(2_440_300_000); err != nil {
				t.Fatal(err)
			}
			setup(b)
			ch, err := d.StreamIQ(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if p := toneAt(nextBurst(t, ch), 0); p < 0.95 {
				t.Fatalf("burst after recovery: power at DC %.3f", p)
			}
			if _, dmg := d.Stats(); dmg != 1 {
				t.Fatalf("damaged = %d, want 1", dmg)
			}
		})
	}
}

// "ERR gain" (a manual gain that did not take, seen on the S3 and C3
// before the 8 Nov 2026 fix) sets the gain again and captures again.
func TestErrGainReappliesGain(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	if err := d.SetGain(300); err != nil {
		t.Fatal(err)
	}
	b.SetErrReplies("ERR gain")
	ch, err := d.StreamIQ(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	nextBurst(t, ch)
	n := 0
	for _, c := range b.Commands() {
		if c == "GAIN MANUAL 30" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("GAIN MANUAL 30 sent %d times, want 2", n)
	}
}

func TestErrBusyEndsStream(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	b.SetErrReplies("ERR busy")
	ch, err := d.StreamIQ(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	var re *ReplyError
	if err := d.StreamErr(); !errors.As(err, &re) || re.Code() != "busy" || !strings.Contains(err.Error(), "RELEASE") {
		t.Fatalf("StreamErr = %v", err)
	}
}

// captures counts the capture commands the board has been sent.
func captures(b *espsdrtest.Board) int {
	n := 0
	for _, c := range b.Commands() {
		if strings.HasPrefix(c, "CAP16 ") || strings.HasPrefix(c, "CAP20 ") {
			n++
		}
	}
	return n
}

// After SetCenterFreq returns, the only bursts from the old frequency are
// the ones already in the channel: the burst that was waiting to be
// delivered, with the queue full, is dropped.
func TestRetuneDropsStaleBursts(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	if err := d.SetCenterFreq(2_440_300_000); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch, err := d.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nextBurst(t, ch)
	// Let the queue fill and the next burst be captured behind it: one
	// taken, burstDepth queued, one waiting. Waited for, not slept for: a
	// loaded CI runner did not fill the queue in a fixed 50 ms (#1591).
	deadline := time.Now().Add(10 * time.Second)
	for (len(ch) < burstDepth || captures(b) < burstDepth+2) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(ch) != burstDepth {
		t.Fatalf("queue holds %d bursts, want it full (%d)", len(ch), burstDepth)
	}
	if n := captures(b); n < burstDepth+2 {
		t.Fatalf("%d captures sent, want %d: no burst waiting behind the queue", n, burstDepth+2)
	}
	time.Sleep(20 * time.Millisecond) // the waiting burst's transfer
	if err := d.SetCenterFreq(2_441_300_000); err != nil {
		t.Fatal(err)
	}
	for range len(ch) {
		<-ch
	}
	for range 10 {
		// The tone is now 1 MHz below the new centre.
		if p := toneAt(nextBurst(t, ch), -1e6/16e6); p < 0.95 {
			t.Fatalf("a burst after the retune has %.3f of its power at −1 MHz", p)
		}
	}
}

func TestCloseReleasesTheBoard(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	d, err := Open(Spec{Port: "/dev/ttyACM9"}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := d.StreamIQ(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	nextBurst(t, ch)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	cmds := b.Commands()
	if cmds[len(cmds)-1] != "RELEASE" {
		t.Fatalf("last command %q, want RELEASE", cmds[len(cmds)-1])
	}
	if err := d.SetCenterFreq(2_440_000_000); err == nil {
		t.Fatal("SetCenterFreq after Close succeeded")
	}
}

// Behind a USB-UART bridge the board is reset with RTS (EN) while DTR
// (GPIO0) stays low, and a board that does not answer at 2 Mbaud is tried
// at 1 Mbaud.
func TestBridgeResetAndBaudFallback(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Native = false
	b.Baud = 1_000_000
	b.Transport = "TRANSPORT UART 1000000"
	withBoard(t, b, serialport.KindUARTBridge)
	d, err := Open(Spec{Port: "/dev/ttyUSB0"}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Board().Baud != 1_000_000 || d.Board().Reset != ResetBridge {
		t.Fatalf("board = %+v", d.Board())
	}
	pulse := []string{"DTR=0", "RTS=1", "DTR=0", "RTS=0"}
	if got := b.Lines(); !slices.Equal(got, append(append([]string{}, pulse...), pulse...)) {
		t.Fatalf("control lines %q, want the reset pulse at each of the two rates", got)
	}
}

// A board on USB Serial/JTAG that answers is not reset; one that is silent
// is reset once (DTR falling while RTS is high) and then answers.
func TestJTAGResetsOnlyASilentBoard(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	d, err := Open(Spec{Port: "/dev/ttyACM0"}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if got := b.Lines(); len(got) != 0 {
		t.Fatalf("a board that answered had its lines driven: %q", got)
	}

	b2 := espsdrtest.NewBoard(t)
	b2.SilentTillJTAG = true
	withBoard(t, b2, serialport.KindUSBSerialJTAG)
	d, err = Open(Spec{Port: "/dev/ttyACM0"}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if got := b2.Lines(); !slices.Equal(got, []string{"DTR=0", "RTS=0"}) {
		t.Fatalf("control lines %q, want DTR then RTS low", got)
	}
}

// An ESP32-S2 on its USB-OTG port gets DTR low, then RTS low, before the
// first SYNC.
func TestS2Start(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Info = "S2SDR 6 burst 12284"
	withBoard(t, b, serialport.KindUSBOTGCDC)
	d, err := Open(Spec{Port: "/dev/ttyACM0"}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := b.Lines(); !slices.Equal(got, []string{"DTR=0", "RTS=0"}) {
		t.Fatalf("control lines %q", got)
	}
	if d.BurstSamples() != 8192 {
		t.Fatalf("S2 burst %d, want 8192", d.BurstSamples())
	}
}

func TestParseReset(t *testing.T) {
	for in, want := range map[string]Reset{"": ResetAuto, "Bridge": ResetBridge, "jtag": ResetJTAG, "none": ResetNone, "s2": ResetS2} {
		if got, err := ParseReset(in); err != nil || got != want {
			t.Errorf("ParseReset(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseReset("dtr"); err == nil {
		t.Error("ParseReset(dtr) accepted")
	}
}
