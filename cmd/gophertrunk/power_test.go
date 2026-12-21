package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
)

func TestParsePowerDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"10":    10 * time.Second,
		"0.5":   500 * time.Millisecond,
		"250ms": 250 * time.Millisecond,
		"1m30s": 90 * time.Second,
	} {
		got, err := parsePowerDuration(in)
		if err != nil || got != want {
			t.Errorf("%q = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ten", "NaN"} {
		if _, err := parsePowerDuration(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// fakeRTLTCP is a minimal rtl_tcp server: it sends the 12-byte header, obeys
// set-frequency and set-sample-rate commands, and streams u8 IQ in real time
// holding one carrier at toneHz whenever it is inside the tuned band.
type fakeRTLTCP struct {
	ln     net.Listener
	toneHz float64

	mu     sync.Mutex
	freq   float64
	rate   float64
	tunes  []uint32
	closed chan struct{}
	// fmToneHz / fmDevHz frequency-modulate the carrier with a tone when
	// set (setFM): a transmitter with audio on it, for `listen`.
	fmToneHz, fmDevHz float64
}

// setFM puts a tone at toneHz, ±devHz of deviation, on the carrier.
func (s *fakeRTLTCP) setFM(toneHz, devHz float64) {
	s.mu.Lock()
	s.fmToneHz, s.fmDevHz = toneHz, devHz
	s.mu.Unlock()
}

func newFakeRTLTCP(t *testing.T, toneHz float64) *fakeRTLTCP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeRTLTCP{ln: ln, toneHz: toneHz, rate: 2_048_000, closed: make(chan struct{})}
	go s.serve()
	t.Cleanup(func() { close(s.closed); ln.Close() })
	return s
}

func (s *fakeRTLTCP) serve() {
	conn, err := s.ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	hdr := []byte{'R', 'T', 'L', '0', 0, 0, 0, 5, 0, 0, 0, 29} // R820T, 29 gains
	if _, err := conn.Write(hdr); err != nil {
		return
	}
	go func() { // commands: 1-byte op + big-endian uint32
		var pkt [5]byte
		for {
			if _, err := io.ReadFull(conn, pkt[:]); err != nil {
				return
			}
			v := binary.BigEndian.Uint32(pkt[1:])
			s.mu.Lock()
			switch pkt[0] {
			case 0x01:
				s.freq = float64(v)
				s.tunes = append(s.tunes, v)
			case 0x02:
				s.rate = float64(v)
			}
			s.mu.Unlock()
		}
	}()
	const tick = 5 * time.Millisecond
	var n int64
	buf := make([]byte, 0, 1<<16)
	for {
		select {
		case <-s.closed:
			return
		case <-time.After(tick):
		}
		s.mu.Lock()
		freq, rate := s.freq, s.rate
		fmTone, fmDev := s.fmToneHz, s.fmDevHz
		s.mu.Unlock()
		off := s.toneHz - freq
		inBand := math.Abs(off) < rate/2
		buf = buf[:0]
		for i := 0; i < int(rate*tick.Seconds()); i++ {
			iv, qv := 0.0, 0.0
			if inBand {
				ph := 2 * math.Pi * off * float64(n) / rate
				if fmDev > 0 {
					// The phase of a carrier whose frequency swings ±fmDev
					// at fmTone.
					ph += fmDev / fmTone * math.Sin(2*math.Pi*fmTone*float64(n)/rate)
				}
				iv, qv = 0.5*math.Cos(ph), 0.5*math.Sin(ph)
			}
			buf = append(buf, byte(math.Round(127.5+127.5*iv)), byte(math.Round(127.5+127.5*qv)))
			n++
		}
		if _, err := conn.Write(buf); err != nil {
			return
		}
	}
}

func (s *fakeRTLTCP) tuned() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]uint32(nil), s.tunes...)
}

// TestPowerSweepOverRTLTCP drives the #1230 path end to end: the real rtl_tcp
// driver against a server streaming one carrier, the CLI's settling IQ source,
// and the CSV writer. Each hop must be tuned on the server, and the CSV's
// loudest bin must sit at the carrier's frequency.
func TestPowerSweepOverRTLTCP(t *testing.T) {
	const (
		rate   = 240_000
		toneHz = 100_333_000.0
	)
	srv := newFakeRTLTCP(t, toneHz)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, name, err := openPowerDevice(srv.ln.Addr().String(), "", "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if !strings.HasPrefix(name, "rtl_tcp ") {
		t.Fatalf("device name %q", name)
	}
	if err := dev.SetSampleRate(rate); err != nil {
		t.Fatal(err)
	}
	r, _ := powersweep.ParseRange("100.0M:100.6M:2k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	src, err := newPowerIQSource(ctx, dev, rate, 60*time.Millisecond, log)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	w := bufio.NewWriter(&out)
	err = runPowerSweeps(ctx, src, plan, powersweep.Integration{Samples: 20 * plan.FFTSize}, powerSchedule{every: time.Second, single: true},
		w, nil, time.Now, sleepCtx, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := srv.tuned()
	if len(got) != len(plan.Hops) {
		t.Fatalf("server saw %d tunes %v, want one per hop (%d)", len(got), got, len(plan.Hops))
	}
	for i, h := range plan.Hops {
		if uint64(got[i]) != h.CenterHz {
			t.Fatalf("tune %d = %d Hz, want %d", i, got[i], h.CenterHz)
		}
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
	if math.Abs(bestHz-toneHz) > plan.BinHz {
		t.Fatalf("loudest bin at %.0f Hz, want within %.0f Hz of %.0f", bestHz, plan.BinHz, toneHz)
	}
	// A 0.5-amplitude carrier is about −6 dBFS (−8..−9.5 dBFS through the Hann window).
	if bestDB < -11 || bestDB > -6 {
		t.Fatalf("loudest bin %.1f dBFS, want about −8", bestDB)
	}
}

// TestRunPowerSweepsHonoursExitTimer: sweeps repeat every interval and stop
// once the next one would start after the exit time (rtl_power's -e).
func TestRunPowerSweepsHonoursExitTimer(t *testing.T) {
	r, _ := powersweep.ParseRange("100M:100.1M:10k")
	plan, err := powersweep.NewPlan(r, 240_000, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	sleep := func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil }
	src := &silentSource{}
	var out bytes.Buffer
	w := bufio.NewWriter(&out)
	err = runPowerSweeps(context.Background(), src, plan, powersweep.Integration{Samples: plan.FFTSize},
		powerSchedule{every: 10 * time.Second, stopAfter: 35 * time.Second}, w, nil, now, sleep, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Sweeps at 0, 10, 20 and 30 s; the one at 40 s is past the 35 s exit.
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if want := 4 * len(plan.Hops); len(lines) != want {
		t.Fatalf("%d lines, want %d", len(lines), want)
	}
	if !strings.HasPrefix(lines[len(lines)-1], "2026-10-03, 12:00:30, ") {
		t.Fatalf("last sweep stamped %q, want 12:00:30", lines[len(lines)-1][:22])
	}
}

type silentSource struct{}

func (silentSource) Tune(uint64) error { return nil }
func (silentSource) Capture(_ context.Context, n int) ([]complex64, error) {
	return make([]complex64, n), nil
}

// slowFFTSource stands in for a phone whose FFT runs at a fraction of real
// time: each Capture advances the fake clock by n/rate/speed.
type slowFFTSource struct {
	rate, speed float64
	clock       *time.Time
}

func (s *slowFFTSource) Tune(uint64) error { return nil }
func (s *slowFFTSource) Capture(_ context.Context, n int) ([]complex64, error) {
	*s.clock = s.clock.Add(time.Duration(float64(n) / s.rate / s.speed * float64(time.Second)))
	return make([]complex64, n), nil
}

// TestRunPowerSweepsKeepsIntervalWhenFFTIsSlow is the #1230 report: on a phone
// that FFTs at half real time, `power -i 10 -e 35` must still sweep every 10 s
// (at 0, 10, 20, 30 s) and say once that it averaged fewer samples. Fail-first:
// each sweep took 20 s, so sweeps ran at 0, 20 and 40 s instead.
func TestRunPowerSweepsKeepsIntervalWhenFFTIsSlow(t *testing.T) {
	const rate = 2_400_000
	r, _ := powersweep.ParseRange("88M:94M:10k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	sleep := func(_ context.Context, d time.Duration) error {
		if d > 0 {
			clock = clock.Add(d)
		}
		return nil
	}
	src := &slowFFTSource{rate: rate, speed: 0.5, clock: &clock}
	every := 10 * time.Second
	integ := powerIntegration(every, rate, len(plan.Hops), 0)
	var out, notes bytes.Buffer
	w := bufio.NewWriter(&out)
	err = runPowerSweeps(context.Background(), src, plan, integ,
		powerSchedule{every: every, stopAfter: 35 * time.Second}, w, &notes, now, sleep, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if want := 4 * len(plan.Hops); len(lines) != want {
		t.Fatalf("%d CSV lines, want %d (sweeps at 0, 10, 20, 30 s)", len(lines), want)
	}
	if n := strings.Count(notes.String(), "can't keep up"); n != 1 {
		t.Fatalf("slow-CPU note printed %d times, want once:\n%s", n, notes.String())
	}
}

// settlingSource keeps up with real time (each Capture advances the fake clock
// by n/rate) and, like streamIQSource, spends settle of wall time discarding
// IQ on every retune.
type settlingSource struct {
	rate   float64
	settle time.Duration
	clock  *time.Time
}

func (s *settlingSource) Tune(uint64) error { *s.clock = s.clock.Add(s.settle); return nil }
func (s *settlingSource) Capture(_ context.Context, n int) ([]complex64, error) {
	*s.clock = s.clock.Add(time.Duration(float64(n) / s.rate * float64(time.Second)))
	return make([]complex64, n), nil
}

// TestRunPowerSweepsNoSlowCPUNoteWhenRealTime is the 22 Oct #1230 PC run:
// `power -f 88M:108M:10k -i 30` on a desktop printed "the FFT can't keep up
// … averaged 98% of its samples". Each hop asked for its whole 2.5 s share of
// samples but had only 2.5 s less the 50 ms retune settle to collect them, so
// no hop could fill the request on any CPU. Fail-first: the old request size
// prints the note here; a CPU that keeps up must not, and each hop must
// integrate what real time delivered after the settle.
func TestRunPowerSweepsNoSlowCPUNoteWhenRealTime(t *testing.T) {
	for _, settle := range []time.Duration{powerSettleLocal, powerSettleRTLTCP} {
		const rate = 2_400_000
		r, _ := powersweep.ParseRange("88M:108M:10k")
		plan, err := powersweep.NewPlan(r, rate, 0.25)
		if err != nil {
			t.Fatal(err)
		}
		clock := time.Date(2026, 10, 22, 16, 25, 8, 0, time.UTC)
		now := func() time.Time { return clock }
		src := &settlingSource{rate: rate, settle: settle, clock: &clock}
		every := 30 * time.Second
		integ := powerIntegration(every, rate, len(plan.Hops), settle)
		var out, notes bytes.Buffer
		w := bufio.NewWriter(&out)
		err = runPowerSweeps(context.Background(), src, plan, integ,
			powerSchedule{every: every, single: true}, w, &notes, now, sleepCtx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if notes.Len() != 0 {
			t.Fatalf("settle %v: real-time CPU got the slow-CPU note:\n%s", settle, notes.String())
		}
		realTime := (every/time.Duration(len(plan.Hops)) - settle).Seconds() * rate
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			n, err := strconv.Atoi(strings.Split(line, ", ")[5])
			if err != nil {
				t.Fatal(err)
			}
			if float64(n) < 0.99*realTime || float64(n) > realTime+float64(plan.FFTSize) {
				t.Fatalf("settle %v: hop integrated %d samples, want about %.0f (real time after the settle)", settle, n, realTime)
			}
		}
	}
}

// TestPowerIQSourceDropsQuietly: `power` expects to fall behind real time on a
// slow CPU and reports it once itself, so its IQ stream must not log the
// per-second "hunt: decode falling behind" WARN the reporter saw flood their
// terminal (#1230). Drops are still counted.
func TestPowerIQSourceDropsQuietly(t *testing.T) {
	var logBuf bytes.Buffer
	ch := make(chan []complex64, 4)
	s := &streamIQSource{
		ch:         ch,
		bufCh:      make(chan []complex64, 1),
		log:        slog.New(slog.NewTextHandler(&logBuf, nil)),
		quietDrops: true,
	}
	for i := 0; i < 4; i++ {
		ch <- make([]complex64, 8)
	}
	close(ch)
	s.forward(context.Background())
	if s.dropped.Load() == 0 {
		t.Fatal("no drops counted; the test did not overfill the slack queue")
	}
	if logBuf.Len() != 0 {
		t.Fatalf("power's IQ stream logged on drops: %s", logBuf.String())
	}
}

// TestPowerPlanSummaryExplainsBinChoice pins the banner for #1230's command
// (-f 88M:108M:10k at 2.4 MS/s): the reporter read "192 × 9375.0 Hz bins" as
// wrong for a 10 kHz request, so the banner must say where 9375 and 192 come
// from. A request that is met exactly prints the layout line alone.
func TestPowerPlanSummaryExplainsBinChoice(t *testing.T) {
	r, err := powersweep.ParseRange("88M:108M:10k")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := powersweep.NewPlan(r, 2_400_000, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	// docs/power-sweep.md quotes these numbers.
	if n, last := len(plan.Hops), plan.Hops[len(plan.Hops)-1].Bins; n != 12 || last != 22 {
		t.Fatalf("plan has %d hops, last with %d bins; docs say 12 and 22", n, last)
	}
	got := powerPlanSummary("rtlsdr[00000001]", r, plan, 30*time.Second)
	for _, want := range []string{
		"12 hops of 192 × 9375.0 Hz bins (256-point FFT), 30s per sweep",
		"2400000 S/s ÷ 256 = 9375.0 Hz",
		"10000 Hz asked for",
		"centre 192 of 256 bins (1800.0 kHz, -crop 0.25)",
		"a CSV line has 192 values",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("banner missing %q:\n%s", want, got)
		}
	}

	exact, err := powersweep.ParseRange("88M:108M:9375")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = powersweep.NewPlan(exact, 2_400_000, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if got := powerPlanSummary("x", exact, plan, 30*time.Second); strings.Count(got, "\n") != 1 {
		t.Errorf("exact bin request should print the layout line only, got:\n%s", got)
	}
}

// shortHopsSource keeps up with real time, except that the hops listed in
// speed (by index across the whole run) deliver at that fraction of real
// time: each Capture advances the fake clock by n/rate/speed.
type shortHopsSource struct {
	rate  float64
	speed map[int]float64
	clock *time.Time
	hop   int
}

func (s *shortHopsSource) Tune(uint64) error { s.hop++; return nil }
func (s *shortHopsSource) Capture(_ context.Context, n int) ([]complex64, error) {
	sp := 1.0
	if v, ok := s.speed[s.hop-1]; ok {
		sp = v
	}
	*s.clock = s.clock.Add(time.Duration(float64(n) / s.rate / sp * float64(time.Second)))
	return make([]complex64, n), nil
}

// TestRunPowerSweepsShortWithoutDropsIsNotTheCPU is the 23 Oct #1230 S5 run:
// hops 1-3 of the first sweep integrated 46 %, 41 % and 69 % of real time and
// every later hop filled, with no IQ dropped on the way to the FFT. The CPU
// kept up (it took every sample the dongle delivered), so the note must not
// blame it. Fail-first: the old note said "the FFT can't keep up" here.
func TestRunPowerSweepsShortWithoutDropsIsNotTheCPU(t *testing.T) {
	const rate = 2_400_000
	r, _ := powersweep.ParseRange("88M:108M:10k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 10, 23, 8, 29, 34, 0, time.UTC)
	now := func() time.Time { return clock }
	sleep := func(_ context.Context, d time.Duration) error {
		if d > 0 {
			clock = clock.Add(d)
		}
		return nil
	}
	src := &shortHopsSource{rate: rate, speed: map[int]float64{0: 0.46, 1: 0.41, 2: 0.69}, clock: &clock}
	every := 30 * time.Second
	integ := powerIntegration(every, rate, len(plan.Hops), 0)
	var out, notes bytes.Buffer
	err = runPowerSweeps(context.Background(), src, plan, integ,
		powerSchedule{every: every, stopAfter: 90 * time.Second}, bufio.NewWriter(&out), &notes, now, sleep,
		func() uint64 { return 0 })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(notes.String(), "can't keep up") {
		t.Fatalf("blamed the CPU for a short sweep with no IQ dropped:\n%s", notes.String())
	}
	if n := strings.Count(notes.String(), "the SDR delivered about"); n != 1 {
		t.Fatalf("delivery note printed %d times, want once:\n%s", n, notes.String())
	}
	if !strings.Contains(notes.String(), "sweep 1 ") {
		t.Fatalf("note does not name the short sweep:\n%s", notes.String())
	}
}

// TestRunPowerSweepsShortWithDropsIsTheCPU: a short sweep that dropped IQ on
// the way to the FFT is the CPU (the 23 Oct S5 Neo run, ~38 % on every hop),
// and the note says how many chunks went.
func TestRunPowerSweepsShortWithDropsIsTheCPU(t *testing.T) {
	const rate = 2_400_000
	r, _ := powersweep.ParseRange("88M:108M:10k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 10, 23, 14, 57, 43, 0, time.UTC)
	now := func() time.Time { return clock }
	src := &slowFFTSource{rate: rate, speed: 0.38, clock: &clock}
	every := 30 * time.Second
	integ := powerIntegration(every, rate, len(plan.Hops), 0)
	var drops uint64
	countingDrops := func() uint64 { drops += 500; return drops }
	var out, notes bytes.Buffer
	err = runPowerSweeps(context.Background(), src, plan, integ,
		powerSchedule{every: every, single: true}, bufio.NewWriter(&out), &notes, now, sleepCtx, countingDrops)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notes.String(), "can't keep up") || !strings.Contains(notes.String(), "(500 IQ chunks dropped)") {
		t.Fatalf("want the slow-CPU note with the drop count:\n%s", notes.String())
	}
}
