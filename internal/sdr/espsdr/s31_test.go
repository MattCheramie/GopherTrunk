package espsdr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"math"
	"math/cmplx"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

func openS31(t *testing.T, b *espsdrtest.S31Board, spec Spec) *NetDevice {
	t.Helper()
	spec.Host = b.Host
	d, err := OpenNet(spec, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func streamS31(t *testing.T, d *NetDevice, rate uint32, hz uint64) <-chan []complex64 {
	t.Helper()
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
	return ch
}

// eventually polls cond for up to 10 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// drainAll keeps reading ch in the background so the stream keeps
// flowing.
func drainAll(ch <-chan []complex64) {
	go func() {
		for range ch {
		}
	}()
}

// onSlowLink puts the fake board on a 100 Mbit/s link, so a 4 MS/s stream
// is the board's own 4 MS/s: a quarter of the packets of the 16 MS/s a
// Gigabit link gets. A test that counts loss exactly uses it, because a
// loaded test runner's default socket buffer (208 KiB on Linux) holds only
// a few milliseconds of 16 MS/s, and a packet the kernel drops is real
// loss the driver counts.
func onSlowLink(b *espsdrtest.S31Board) {
	b.Set(func(b *espsdrtest.S31Board) { b.LinkMbps = 100 })
}

// untilTone discards chunks until one holds a tone at cyc cycles per
// sample, as a stream reaches it after a retune.
func untilTone(t *testing.T, ch <-chan []complex64, cyc float64) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case c, ok := <-ch:
			if !ok {
				t.Fatal("stream closed before the tone")
			}
			if len(c) >= 4096 && toneLevel(c[len(c)-4096:], cyc) > 0.1 {
				return
			}
		case <-deadline:
			t.Fatal("the tone never appeared")
		}
	}
}

// hasPrefix reports whether got begins with want: the supervisor may ask
// for a status at any time on a slow runner.
func hasPrefix(got, want []string) bool {
	return len(got) >= len(want) && slices.Equal(got[:len(want)], want)
}

// TestESR2HeaderLayout pins the packet's byte offsets to literal bytes
// laid out from the firmware's stream.h: "ESR2", version 2, 8 bits,
// epoch, rate, position, time, then (I, Q) int8 pairs.
func TestESR2HeaderLayout(t *testing.T) {
	p := []byte{
		'E', 'S', 'R', '2',
		0x02, 0x00, // version
		0x08, 0x00, // bits
		0x05, 0x00, 0x00, 0x00, // epoch 5
		0x00, 0x09, 0x3d, 0x00, // 4 000 000 S/s
		0xa0, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, // position 672
		0x40, 0x42, 0x0f, 0x00, 0x00, 0x00, 0x00, 0x00, // 1 000 000 µs
	}
	p = append(p, make([]byte, 1344)...)
	p[32], p[33] = 0x7f, 0x80 // I = 127, Q = -128: no negation
	h, err := ParseESR2(p)
	if err != nil {
		t.Fatal(err)
	}
	want := ESR2Header{Epoch: 5, Rate: 4_000_000, Position: 672, TimeUS: 1_000_000}
	if h != want {
		t.Fatalf("header %+v, want %+v", h, want)
	}
	iq := make([]int8, 1344)
	iq[0], iq[1] = 127, -128
	if got := AppendESR2(nil, want, iq); string(got) != string(p) {
		t.Fatal("AppendESR2 does not give the same bytes")
	}
	bad := func(name string, f func(q []byte) []byte) {
		t.Helper()
		q := f(slices.Clone(p))
		if _, err := ParseESR2(q); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	bad("short", func(q []byte) []byte { return q[:1375] })
	bad("magic", func(q []byte) []byte { q[3] = '1'; return q })
	bad("version", func(q []byte) []byte { q[4] = 1; return q })
	bad("bits", func(q []byte) []byte { q[6] = 10; return q })
	bad("rate", func(q []byte) []byte { binary.LittleEndian.PutUint32(q[12:], 5_000_000); return q })
}

// TestS31LinkArithmetic: 40 MS/s with UDP, IP and Ethernet framing is
// 686.7 Mbit/s, and 100 Mbit/s carries about 5.8 MS/s.
func TestS31LinkArithmetic(t *testing.T) {
	if got := S31LinkMbps(40_000_000); math.Abs(got-686.7) > 0.05 {
		t.Errorf("40 MS/s needs %.2f Mbit/s, want 686.7", got)
	}
	if got := S31MaxRateOnLink(100) / 1e6; math.Abs(got-5.83) > 0.01 {
		t.Errorf("100 Mbit/s carries %.3f MS/s, want 5.83", got)
	}
}

func TestS31Address(t *testing.T) {
	cases := []struct {
		in   string
		host string
		port int
		ok   bool
	}{
		{"192.168.1.50", "192.168.1.50", 80, true},
		{"192.168.1.50:8080", "192.168.1.50", 8080, true},
		{"http://esp-sdr.local", "esp-sdr.local", 80, true},
		{"HTTP://esp-sdr.local:81/", "esp-sdr.local", 81, true},
		{"/dev/ttyACM0", "", 0, false},
		{"COM5", "", 0, false},
		{"esp-sdr.local", "", 0, false},
		{"/dev/cu.usbmodem1101", "", 0, false},
		{"192.168.1.50:99999", "", 0, false},
		{"", "", 0, false},
	}
	for _, c := range cases {
		host, port, ok := S31Address(c.in)
		if ok != c.ok || (ok && (host != c.host || port != c.port)) {
			t.Errorf("S31Address(%q) = %q %d %v, want %q %d %v", c.in, host, port, ok, c.host, c.port, c.ok)
		}
	}
	if got := s31Serial("192.168.1.50"); got != "espsdr:192.168.1.50" {
		t.Errorf("serial %q", got)
	}
	if got := s31Serial("http://esp-sdr.local:8080"); got != "espsdr:esp-sdr.local-8080" {
		t.Errorf("serial %q", got)
	}
}

func TestS31RatePlan(t *testing.T) {
	cases := []struct {
		out, pinned uint32
		link        int
		board       uint32
		m           int
		err         bool
	}{
		{16_000_000, 0, 1000, 16_000_000, 1, false},
		{20_000_000, 0, 100, 20_000_000, 1, false}, // the link check refuses it at stream start
		{4_000_000, 0, 1000, 16_000_000, 4, false}, // filtered, not the firmware's aliasing 4 MS/s
		{8_000_000, 0, 1000, 16_000_000, 2, false},
		{4_000_000, 0, 0, 16_000_000, 4, false},  // link unknown
		{4_000_000, 0, 100, 4_000_000, 1, false}, // 100 Mbit/s: only the firmware's own
		{2_000_000, 0, 1000, 16_000_000, 8, false},
		{2_500_000, 0, 1000, 20_000_000, 8, false},
		{5_000_000, 0, 1000, 20_000_000, 4, false},
		{2_000_000, 0, 100, 0, 0, true}, // needs 16 MS/s on the link
		{2_400_000, 0, 1000, 0, 0, true},
		{40_000_000, 0, 1000, 0, 0, true}, // more than GopherTrunk takes
		{1_000_000, 0, 1000, 0, 0, true},  // below s31MinOutRate
		{20_000_000, 40_000_000, 1000, 40_000_000, 2, false},
		{4_000_000, 40_000_000, 1000, 40_000_000, 10, false},
		{8_000_000, 16_000_000, 1000, 16_000_000, 2, false},
		{40_000_000, 40_000_000, 1000, 0, 0, true},
		{6_000_000, 40_000_000, 1000, 0, 0, true},
		{1_000_000, 40_000_000, 1000, 0, 0, true}, // below s31MinOutRate
	}
	for _, c := range cases {
		board, m, err := s31RatePlan(c.out, c.pinned, c.link)
		if (err != nil) != c.err || board != c.board || m != c.m {
			t.Errorf("plan(%d, %d, %d Mbit/s) = %d %d %v", c.out, c.pinned, c.link, board, m, err)
		}
	}
}

// TestS31StreamDeliversTheAir: the board tunes the whole MHz, the host
// mixes the rest, the tone lands where it is on the air, the board's DC
// is gone, and the start request carries the settings and this host's
// UDP port and nothing the firmware does not take.
func TestS31StreamDeliversTheAir(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) { b.ToneHz = 2_412_300_000 })
	d := openS31(t, b, Spec{})
	if n, burst := sdr.IsBurstDevice(d); burst || n != 0 {
		t.Errorf("an S31 reads as a burst device (%d)", n)
	}
	ch := streamS31(t, d, 4_000_000, 2_412_250_000)
	iq, lens := collect(t, ch, 200_000)
	hz, _ := toneHz(iq[1000:], 4e6)
	if math.Abs(hz-50_000) > 50 {
		t.Errorf("tone at %.1f Hz, want +50 kHz", hz)
	}
	var mean complex128
	for _, s := range iq[50_000:] {
		mean += complex128(s)
	}
	// The tone averages out over the window; what is left is DC.
	if m := cmplx.Abs(mean / complex(float64(len(iq)-50_000), 0)); m > 0.005 {
		t.Errorf("mean %.4f: the board's DC was not removed", m)
	}
	if lens[0] != 20_000 {
		t.Errorf("first chunk %d samples, want 5 ms (20000)", lens[0])
	}
	// On a Gigabit link 4 MS/s is filtered down from 16 on the host: the
	// firmware's own 4 MS/s has no filter and aliases.
	freq, rate, _, _, transport := b.Settings()
	if freq != 2_412_000_000 || rate != 16_000_000 || transport != "ethernet" {
		t.Errorf("board at %d Hz, %d S/s, %s; want 2412 MHz, 16 MS/s, ethernet", freq, rate, transport)
	}
	if got := b.Ops(); !hasPrefix(got, []string{"status", "status", "start"}) {
		t.Errorf("requests %v, want status (open), status, start", got)
	}
	if got := b.RequestKeys("start"); !slices.Equal(got, []string{"frequency,op,port,rate"}) {
		t.Errorf("start carried %v", got)
	}
	// Loss is counted exactly in the tests on the slow link.
	if st := d.StreamStats(); st.Samples == 0 {
		t.Errorf("stats %+v", st)
	}
}

// TestS31AppliesPPM: the crystal runs the LO and the sample clock fast; a
// board corrected by its ppm puts a tone where it is on the air.
func TestS31AppliesPPM(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) { b.PPM, b.ToneHz = 10, 2_440_120_000 })
	d := openS31(t, b, Spec{PPM: 10})
	ch := streamS31(t, d, 4_000_000, 2_440_100_000)
	iq, _ := collect(t, ch, 200_000)
	hz, _ := toneHz(iq[1000:], 4e6)
	// Uncorrected the tone would sit 24.4 kHz low.
	if math.Abs(hz-20_000) > 30 {
		t.Errorf("tone at %.1f Hz, want +20 kHz", hz)
	}
}

// TestS31CountsWhatIsLost: a position jump is lost samples, a repeated
// position a duplicate, a packet of the previous epoch stale, a datagram
// that is not ESR2 invalid; the stream runs on through all of them.
func TestS31CountsWhatIsLost(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	onSlowLink(b)
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 50_000)
	b.DropNext(3)
	b.DuplicateNext()
	b.StaleNext(2)
	b.JunkNext(2)
	drainAll(ch)
	eventually(t, "the faults to be counted", func() bool {
		st := d.StreamStats()
		return st.LostSamples == 3*ESR2PacketSamples && st.Gaps == 1 && st.Duplicates == 1 && st.Stale == 2 && st.Invalid == 2
	})
	if st := d.StreamStats(); st.Restarts != 0 {
		t.Errorf("stats %+v", st)
	}
}

// TestS31RetuneLosesNothing: a retune by more than a whole MHz is a
// configure request; its new epoch's samples are not counted as lost.
func TestS31RetuneLosesNothing(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	onSlowLink(b)
	b.Set(func(b *espsdrtest.S31Board) { b.ToneHz = 2_420_150_000 })
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 40_000)
	if err := d.SetCenterFreqHz(2_420_100_000); err != nil {
		t.Fatal(err)
	}
	if got := b.RequestKeys("configure"); !slices.Equal(got, []string{"frequency,op"}) {
		t.Errorf("configure carried %v", got)
	}
	// What was queued before the retune comes first; then measure the
	// tone.
	untilTone(t, ch, 50_000/4e6)
	iq, _ := collect(t, ch, 100_000)
	if hz, _ := toneHz(iq, 4e6); math.Abs(hz-50_000) > 50 {
		t.Errorf("tone at %.1f Hz after the retune, want +50 kHz", hz)
	}
	if st := d.StreamStats(); st.LostSamples != 0 || st.Gaps != 0 || st.Restarts != 0 {
		t.Errorf("a retune counted as loss: %+v", st)
	}
	// A retune within the MHz only moves the host's mix.
	n := len(b.Requests())
	if err := d.SetCenterFreqHz(2_420_200_000); err != nil {
		t.Fatal(err)
	}
	if len(b.Requests()) != n {
		t.Errorf("a retune within the MHz sent %v", b.Ops()[n:])
	}
}

// TestS31CountsARestartOfTheBoardsOwn: the board begins a new epoch on its
// own (its recalibration); the time it lost is read from its clock.
func TestS31CountsARestartOfTheBoardsOwn(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	onSlowLink(b)
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 40_000)
	b.Recalibrate(5000)
	drainAll(ch)
	eventually(t, "the restart", func() bool { return d.StreamStats().Restarts == 1 })
	eventually(t, "the loss", func() bool { return d.StreamStats().LostSamples > 0 })
	// 5 ms at the board's 4 MS/s, give or take the clock's whole
	// microseconds.
	if lost := d.StreamStats().LostSamples; lost < 19_990 || lost > 20_010 {
		t.Errorf("lost %d board samples, want about 20000", lost)
	}
	if ops := b.Ops(); slices.Contains(ops, "configure") {
		t.Errorf("settings were unchanged, yet the driver sent %v", ops)
	}
}

// TestS31PutsBackSettingsAnotherClientChanged: the board's web page
// retunes it; the driver sees the epoch it did not ask for and puts its
// own frequency back.
func TestS31PutsBackSettingsAnotherClientChanged(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 40_000)
	b.ChangeByOther(map[string]uint32{"frequency": 2_450_000_000})
	drainAll(ch)
	eventually(t, "the frequency back", func() bool {
		f, _, _, _, _ := b.Settings()
		return f == 2_412_000_000 && slices.Contains(b.Ops(), "configure")
	})
}

// TestS31StartsAgainAfterTheBoardStops: a board that stops streaming (a
// reboot, another client's stop) is started again after a stall.
func TestS31StartsAgainAfterTheBoardStops(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 40_000)
	b.StopStreaming()
	// Count what arrives: what was queued before the stop first, then,
	// after the stall, what the started stream brings.
	var got atomic.Int64
	go func() {
		for c := range ch {
			got.Add(int64(len(c)))
		}
	}()
	eventually(t, "the stream started again", func() bool { return d.StreamStats().Restarts == 1 })
	at := got.Load()
	eventually(t, "samples from the started stream", func() bool { return got.Load() > at+200_000 })
	starts := 0
	for _, op := range b.Ops() {
		if op == "start" {
			starts++
		}
	}
	if starts != 2 || d.StreamStats().Restarts != 1 || d.StreamErr() != nil {
		t.Errorf("starts %d, stats %+v, err %v", starts, d.StreamStats(), d.StreamErr())
	}
}

// TestS31RetriesAStartTheBoardCouldNotAddress: the firmware refuses a
// start whose destination is not in its ARP cache (and sends an ARP
// request); the driver asks again.
func TestS31RetriesAStartTheBoardCouldNotAddress(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) { b.ARPMisses = 2 })
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 20_000)
	if got := b.Ops(); !hasPrefix(got, []string{"status", "status", "start", "start", "start"}) {
		t.Errorf("requests %v", got)
	}
}

// TestS31RefusesWhatCannotWork: a rate the board's link cannot carry, and
// a board another program streams from over USB.
func TestS31RefusesWhatCannotWork(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) { b.LinkMbps = 100 })
	d := openS31(t, b, Spec{})
	if err := d.SetSampleRate(8_000_000); err != nil {
		t.Fatal(err)
	}
	_, err := d.StreamIQ(context.Background())
	if err == nil || !strings.Contains(err.Error(), "100 Mbit/s") || !strings.Contains(err.Error(), "5.8 MS/s") {
		t.Errorf("8 MS/s on 100 Mbit/s: %v", err)
	}
	// 4 MS/s fits.
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.SetSampleRate(4_000_000); err != nil {
		t.Fatal(err)
	}
	ch, err := d.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	collect(t, ch, 10_000)
	cancel()

	u := espsdrtest.NewS31Board(t)
	u.Set(func(b *espsdrtest.S31Board) { b.USBOwner = true })
	du := openS31(t, u, Spec{})
	if _, err := du.StreamIQ(context.Background()); err == nil || !strings.Contains(err.Error(), "USB") {
		t.Errorf("a board streaming over USB: %v", err)
	}
}

// TestS31Gain: -1 is the PHY's AGC, any other value an index ×10, applied
// with the start.
func TestS31Gain(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	d := openS31(t, b, Spec{})
	if err := d.SetGain(800); err == nil {
		t.Error("index 80 accepted beyond gain_max 69")
	}
	if err := d.SetGain(300); err != nil {
		t.Fatal(err)
	}
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 10_000)
	if _, _, gain, agc, _ := b.Settings(); gain != 30 || agc {
		t.Errorf("gain %d agc %v, want manual 30", gain, agc)
	}
	if err := d.SetGain(-1); err != nil {
		t.Fatal(err)
	}
	if _, _, _, agc, _ := b.Settings(); !agc {
		t.Error("AGC not on")
	}
}

// TestS31DecimatesWith40MSps: a board at 40 MS/s is delivered at 20,
// filtered first: a tone 15 MHz off would otherwise fold to -5 MHz.
func TestS31DecimatesWith40MSps(t *testing.T) {
	level := func(toneHz float64, measureHz float64) float64 {
		b := espsdrtest.NewS31Board(t)
		b.Set(func(b *espsdrtest.S31Board) { b.ToneHz, b.ToneAmp, b.Noise = toneHz, 60, 0.5 })
		d := openS31(t, b, Spec{BoardRate: 40_000_000})
		ch := streamS31(t, d, 20_000_000, 2_412_000_000)
		if d.Decimation() != 2 {
			t.Fatalf("decimation %d", d.Decimation())
		}
		collect(t, ch, 200_000)
		iq, _ := collect(t, ch, 16_384)
		return toneLevel(iq[:16_384], measureHz/20e6)
	}
	inBand := level(2_417_000_000, 5e6)
	folded := level(2_427_000_000, -5e6)
	if db := 20 * math.Log10(folded/inBand); db > -40 {
		t.Errorf("a tone 15 MHz off folds in at %.1f dB, want below -40", db)
	}
}

// TestS31FiltersReducedRates: the firmware's own 4 MS/s takes every 4th
// sample with no filter, so a tone 3 MHz off the centre folds to -1 MHz.
// On a Gigabit link the driver streams 16 MS/s and filters down to 4 on
// the host, and the fold is gone; on a 100 Mbit/s link, which carries no
// more than 5.8 MS/s, it streams the firmware's 4 MS/s and says once that
// it aliases.
func TestS31FiltersReducedRates(t *testing.T) {
	level := func(link int, toneHz, measureHz float64) (float64, uint32, string) {
		b := espsdrtest.NewS31Board(t)
		b.Set(func(b *espsdrtest.S31Board) { b.ToneHz, b.ToneAmp, b.Noise, b.LinkMbps = toneHz, 60, 0.5, link })
		var logs bytes.Buffer
		d, err := OpenNet(Spec{Host: b.Host}, slog.New(slog.NewTextHandler(&logs, nil)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		ch := streamS31(t, d, 4_000_000, 2_412_000_000)
		collect(t, ch, 100_000)
		iq, _ := collect(t, ch, 16_384)
		_, rate, _, _, _ := b.Settings()
		return toneLevel(iq[:16_384], measureHz/4e6), rate, logs.String()
	}
	inBand, rate, logs := level(1000, 2_413_000_000, 1e6)
	if rate != 16_000_000 || strings.Contains(logs, "alias") {
		t.Errorf("Gigabit link: board at %d S/s, logs %q; want 16 MS/s, filtered on the host", rate, logs)
	}
	folded, _, _ := level(1000, 2_415_000_000, -1e6)
	if db := 20 * math.Log10(folded/inBand); db > -40 {
		t.Errorf("Gigabit link: a tone 3 MHz off folds in at %.1f dB, want below -40", db)
	}
	aliased, rate, logs := level(100, 2_415_000_000, -1e6)
	if rate != 4_000_000 {
		t.Errorf("100 Mbit/s link: board at %d S/s, want the firmware's own 4 MS/s", rate)
	}
	if db := 20 * math.Log10(aliased/inBand); db < -6 {
		t.Errorf("100 Mbit/s link: the fold is at %.1f dB; the fake board should alias it as the firmware does", db)
	}
	if strings.Count(logs, "alias") != 1 {
		t.Errorf("100 Mbit/s link: want one aliasing warning, logs %q", logs)
	}
}

// toneLevel is the amplitude at cycles per sample.
func toneLevel(iq []complex64, cyc float64) float64 {
	var acc complex128
	for n, s := range iq {
		acc += complex128(s) * cmplx.Exp(complex(0, -2*math.Pi*cyc*float64(n)))
	}
	return cmplx.Abs(acc) / float64(len(iq))
}

// TestS31CloseStopsTheBoard: Close ends the stream and asks the board to
// stop.
func TestS31CloseStopsTheBoard(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 10_000)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, tr := b.Settings(); tr != "idle" {
		t.Errorf("board left %s", tr)
	}
	if ops := b.Ops(); ops[len(ops)-1] != "stop" {
		t.Errorf("requests %v", ops)
	}
	for range ch {
	}
	if _, err := d.StreamIQ(context.Background()); !errors.Is(err, errClosed) {
		t.Errorf("stream after close: %v", err)
	}
}

// TestS31OpenRefusesOtherFirmware: a board that answers another protocol
// is not the streaming firmware.
func TestS31OpenRefusesOtherFirmware(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) { b.Protocol = 1 })
	if _, err := OpenNet(Spec{Host: b.Host}, quiet); err == nil || !strings.Contains(err.Error(), "protocol 1") {
		t.Errorf("protocol 1: %v", err)
	}
}

// TestS31Driver: the driver lists a board on the network and opens it.
func TestS31Driver(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	drv := New([]Spec{{Host: b.Host}}, quiet)
	infos, err := drv.Enumerate()
	if err != nil || len(infos) != 1 {
		t.Fatalf("enumerate %v %v", infos, err)
	}
	if want := "espsdr:" + strings.ReplaceAll(b.Host, ":", "-"); infos[0].Serial != want {
		t.Errorf("serial %q, want %q", infos[0].Serial, want)
	}
	dev, err := drv.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if _, ok := dev.(*NetDevice); !ok {
		t.Errorf("opened %T", dev)
	}
	if dev.Info().Serial != infos[0].Serial {
		t.Errorf("device serial %q", dev.Info().Serial)
	}
}

// holdStream is noise of sigma steps at rate, with a 1.7 µs hold every
// 139 ms when holds is set.
func holdStream(rate uint32, seconds, sigma float64, holds bool) []byte {
	n := int(seconds * float64(rate))
	rng := rand.New(rand.NewPCG(7, 8))
	// A table of noise read from random places keeps the generation cheap.
	table := make([]byte, 1<<16)
	for i := range table {
		table[i] = byte(clip8(rng.NormFloat64() * sigma))
	}
	out := make([]byte, 0, 2*n)
	holdLen := int(math.Round(1.7e-6 * float64(rate)))
	period := int(0.139 * float64(rate))
	var held [2]byte
	at := 0
	for k := 0; k < n; k++ {
		if k%4096 == 0 {
			at = rng.IntN(len(table) - 2*4096)
		}
		j := at + 2*(k%4096)
		v := [2]byte{table[j], table[j+1]}
		if holds {
			switch off := k % period; {
			case off == 0:
				held = v
			case off < holdLen:
				v = held
			}
		}
		out = append(out, v[0], v[1])
	}
	return out
}

func clip8(v float64) int8 { return int8(max(-128, min(127, math.Round(v)))) }

// runCheck judges 0.6 s (four holds) to keep the test quick.
func runCheck(rate uint32, iq []byte) StreamCheckResult {
	c := newHoldCheckFor(rate, 0.6)
	for i := 0; i < len(iq) && !c.done(); i += 2 * ESR2PacketSamples {
		c.feed(iq[i:min(len(iq), i+2*ESR2PacketSamples)])
	}
	return c.result
}

// TestHoldCheck: the check finds the old builds' holds, passes a clean
// stream, and gives no verdict where a hold cannot be told from noise.
func TestHoldCheck(t *testing.T) {
	if r := runCheck(20_000_000, holdStream(20_000_000, 0.65, 3, true)); r.Verdict != StreamCheckOldFirmware || r.Holds < 4 ||
		math.Abs(r.SpacingSeconds-0.139) > 0.002 {
		t.Errorf("holds every 139 ms: %+v", r)
	}
	if r := runCheck(20_000_000, holdStream(20_000_000, 0.65, 3, false)); r.Verdict != StreamCheckPassed || r.Holds != 0 {
		t.Errorf("clean stream: %+v", r)
	}
	if r := runCheck(16_000_000, holdStream(16_000_000, 0.65, 3, true)); r.Verdict != StreamCheckOldFirmware {
		t.Errorf("holds at 16 MS/s: %+v", r)
	}
	// A stream so quiet that it mostly repeats itself.
	if r := runCheck(20_000_000, holdStream(20_000_000, 0.65, 0.15, true)); r.Verdict != StreamCheckInconclusive {
		t.Errorf("quiet stream: %+v", r)
	}
	if r := runCheck(4_000_000, holdStream(4_000_000, 0.65, 3, true)); r.Verdict != StreamCheckInconclusive || !strings.Contains(r.Why, "16 MS/s") {
		t.Errorf("4 MS/s: %+v", r)
	}
	// A strong signal held at the converter's rail is not a hold.
	rail := holdStream(20_000_000, 0.65, 3, false)
	for k := 0; k+2*1000 < len(rail); k += 2 * 2_000_000 {
		for j := k; j < k+2*1000; j += 2 {
			rail[j], rail[j+1] = 0x7f, 0x80
		}
	}
	if r := runCheck(20_000_000, rail); r.Verdict != StreamCheckPassed {
		t.Errorf("rail runs: %+v", r)
	}
}

// TestS31StreamWarnsOnOldFirmware: a stream with the old builds' holds is
// flagged once it has run a second.
func TestS31StreamWarnsOnOldFirmware(t *testing.T) {
	if testing.Short() {
		t.Skip("streams 16 MS/s for a second")
	}
	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) { b.OldFirmwareHolds = true })
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 16_000_000, 2_412_000_000)
	drainAll(ch)
	deadline := time.Now().Add(30 * time.Second)
	for d.StreamCheck().Verdict == StreamCheckPending && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if r := d.StreamCheck(); r.Verdict != StreamCheckOldFirmware {
		t.Errorf("check %+v", r)
	}
}

// BenchmarkS31Convert is the host's work per packet at 40 MS/s delivered
// at 20: parse, DC removal, the residual mix, the anti-alias filter. Real
// time is 59 524 packets a second, about 16.8 µs each.
func BenchmarkS31Convert(b *testing.B) {
	for _, c := range []struct {
		name      string
		board, to uint32
	}{{"40to20", 40_000_000, 20_000_000}, {"16to4", 16_000_000, 4_000_000}, {"16to8", 16_000_000, 8_000_000}} {
		b.Run(c.name, func(b *testing.B) {
			d := &NetDevice{log: quiet}
			s := &s31Session{d: d, out: make(chan []complex64, 1<<20)}
			p := &s31Params{epoch: 1, ours: true, boardRate: c.board, outRate: c.to, m: int(c.board / c.to), cycles: 0.0123}
			s.params.Store(p)
			ps := &s31Proc{pk: make([]complex64, ESR2PacketSamples)}
			iq := make([]int8, 2*ESR2PacketSamples)
			for i := range iq {
				iq[i] = int8(i*7 + i/3)
			}
			pkt := AppendESR2(nil, ESR2Header{Epoch: 1, Rate: c.board}, iq)
			b.SetBytes(ESR2PacketBytes)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				binary.LittleEndian.PutUint64(pkt[16:], uint64(i)*ESR2PacketSamples)
				s.packet(ps, pkt)
				if len(s.out) > 1000 {
					for len(s.out) > 0 {
						<-s.out
					}
				}
			}
			// Real time allows one packet per 672 board samples.
			b.ReportMetric(float64(ESR2PacketSamples)/float64(c.board)*1e6, "budget-µs/packet")
		})
	}
}
