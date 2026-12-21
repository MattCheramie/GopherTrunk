package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
)

// fakeIIODBoard is a Pluto-shaped iiod: it serves the #1329 reporter's real
// board listing, records every RX LO retune, and answers READBUF with 12-bit
// CS16 samples of one carrier at toneHz whenever it is inside the tuned band.
type fakeIIODBoard struct {
	ln     net.Listener
	xml    []byte
	toneHz float64
	// dc and noise, when set, are added to every sample: the AD9361's own
	// DC offset and its noise floor, as fractions of full scale.
	dc, noise float64
	// truncRate makes the board read its sample rate back one hertz low,
	// as the AD9361 driver does for a rate its clock chain lands a fraction
	// of a hertz under.
	truncRate bool
	// agcJumpFrames, when > 0, models the #1230 PlutoSky's AGC hunting:
	// while gain_control_mode is an AGC mode the DC offset jumps to a new,
	// unrelated value about that often (in frames of agcFFT samples), as it
	// does when the AGC steps its gain. In manual mode the offset is dc,
	// standing still. agcGainDB is what hardwaregain reads back.
	agcJumpFrames float64
	agcFFT        int
	agcGainDB     int
	// otherHz, when set, is a second client of the board: on the first
	// READBUF after this program's tune number otherAfterTune (1-based), or
	// after every tune when otherEveryTune is set, it retunes the RX LO to
	// otherHz, as the second of two `power` runs on one PlutoSky did
	// (#1230). iiod takes a retune from any client and tells no other.
	otherHz        float64
	otherAfterTune int
	otherEveryTune bool
	otherPending   bool

	mu    sync.Mutex
	freq  float64
	rate  float64
	tunes []uint32
	n     int64
	rng   *rand.Rand

	opens    int        // OPEN commands answered
	closes   int        // CLOSE commands answered
	manual   bool       // gain_control_mode is "manual"
	modes    []string   // every gain_control_mode written
	gainsSet []string   // every hardwaregain written
	agcDC    complex128 // the AGC's current offset
}

func newFakeIIODBoard(t *testing.T, toneHz float64) *fakeIIODBoard {
	t.Helper()
	xml, err := os.ReadFile("../../internal/sdr/iio/testdata/plutosky_rev_c_context.xml")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeIIODBoard{ln: ln, xml: xml, toneHz: toneHz, rate: 2_400_000, rng: rand.New(rand.NewSource(1230))}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.handle(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *fakeIIODBoard) handle(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tok := strings.Fields(line)
		if len(tok) == 0 {
			continue
		}
		switch tok[0] {
		case "VERSION":
			io.WriteString(c, "0.26.v0.26\n")
		case "PRINT":
			fmt.Fprintf(c, "%d\n", len(s.xml))
			c.Write(s.xml)
			io.WriteString(c, "\n")
		case "READ":
			// READ <dev> INPUT|OUTPUT <chn> <attr>
			var v string
			switch tok[4] {
			case "frequency_available":
				v = "[46875001 1 6000000000]"
			case "sampling_frequency":
				s.mu.Lock()
				v = strconv.Itoa(int(s.rate))
				if s.truncRate {
					v = strconv.Itoa(int(s.rate) - 1)
				}
				s.mu.Unlock()
			case "hardwaregain":
				s.mu.Lock()
				v = fmt.Sprintf("%d.000000 dB", s.agcGainDB)
				s.mu.Unlock()
			case "frequency":
				if tok[3] != "altvoltage0" {
					io.WriteString(c, "-2\n")
					continue
				}
				s.mu.Lock()
				v = strconv.Itoa(int(s.freq))
				s.mu.Unlock()
			default:
				io.WriteString(c, "-2\n")
				continue
			}
			fmt.Fprintf(c, "%d\n%s\n", len(v), v)
		case "WRITE":
			n, _ := strconv.Atoi(tok[len(tok)-1])
			payload := make([]byte, n)
			if _, err := io.ReadFull(r, payload); err != nil {
				return
			}
			val := strings.TrimRight(string(payload), "\x00")
			switch {
			case tok[1] == "iio:device0" && tok[3] == "altvoltage0" && tok[4] == "frequency":
				hz, _ := strconv.ParseFloat(val, 64)
				s.mu.Lock()
				s.freq = hz
				s.tunes = append(s.tunes, uint32(hz))
				if s.otherHz != 0 && (s.otherEveryTune || len(s.tunes) == s.otherAfterTune) {
					s.otherPending = true
				}
				s.mu.Unlock()
			case tok[1] == "iio:device0" && tok[3] == "voltage0" && tok[4] == "gain_control_mode":
				s.mu.Lock()
				s.manual = val == "manual"
				s.modes = append(s.modes, val)
				s.mu.Unlock()
			case tok[1] == "iio:device0" && tok[3] == "voltage0" && tok[4] == "hardwaregain":
				s.mu.Lock()
				s.gainsSet = append(s.gainsSet, val)
				s.mu.Unlock()
			case tok[1] == "iio:device3" && tok[4] == "sampling_frequency":
				hz, _ := strconv.ParseFloat(val, 64)
				s.mu.Lock()
				s.rate = hz
				s.mu.Unlock()
			}
			fmt.Fprintf(c, "%d\n", n)
		case "OPEN", "CLOSE", "TIMEOUT":
			s.mu.Lock()
			switch tok[0] {
			case "OPEN":
				s.opens++
			case "CLOSE":
				s.closes++
			}
			s.mu.Unlock()
			io.WriteString(c, "0\n")
		case "READBUF":
			nbytes, _ := strconv.Atoi(tok[2])
			s.mu.Lock()
			if s.otherPending {
				s.otherPending = false
				s.freq = s.otherHz
			}
			freq, rate := s.freq, s.rate
			off := s.toneHz - freq
			inBand := math.Abs(off) < rate/2
			buf := make([]byte, nbytes)
			for i := 0; i+4 <= nbytes; i += 4 {
				iv, qv := 0.0, 0.0
				if inBand {
					ph := 2 * math.Pi * off * float64(s.n) / rate
					iv, qv = 0.5*math.Cos(ph), 0.5*math.Sin(ph)
				}
				if s.agcJumpFrames > 0 && !s.manual {
					if s.agcDC == 0 || s.rng.Float64() < 1/(s.agcJumpFrames*float64(s.agcFFT)) {
						s.agcDC = complex(s.rng.NormFloat64(), s.rng.NormFloat64()) * complex(s.dc/math.Sqrt2, 0)
					}
					iv += real(s.agcDC) + s.noise*s.rng.NormFloat64()
					qv += imag(s.agcDC) + s.noise*s.rng.NormFloat64()
				} else if s.noise != 0 {
					iv += s.dc + s.noise*s.rng.NormFloat64()
					qv += s.noise * s.rng.NormFloat64()
				}
				// 12-bit LSB-aligned, full scale 2048 (le:S12/16>>0).
				binary.LittleEndian.PutUint16(buf[i:], uint16(int16(math.Round(2047*iv))))
				binary.LittleEndian.PutUint16(buf[i+2:], uint16(int16(math.Round(2047*qv))))
				s.n++
			}
			s.mu.Unlock()
			// Pace it like a board filling a buffer at the sample rate.
			time.Sleep(time.Duration(float64(nbytes/4) / rate * float64(time.Second)))
			fmt.Fprintf(c, "%d\n00000003\n", nbytes)
			if _, err := c.Write(buf); err != nil {
				return
			}
		case "EXIT":
			return
		default:
			io.WriteString(c, "-22\n")
		}
	}
}

func (s *fakeIIODBoard) tuned() []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]uint32(nil), s.tunes...)
}

// TestPowerSweepOverIIO is the #1230 / #1329 path: `gophertrunk power -iio`
// against a Pluto-shaped iiod serving the reporter's real board listing.
// Before the flag existed `power` read no config, so an `sdr.iio` entry did
// nothing and the reporter's sweep ended in "no SDRs found". Each hop must
// be tuned on the board, the 12-bit samples must arrive at the right level,
// and the CSV's loudest bin must sit at the carrier.
func TestPowerSweepOverIIO(t *testing.T) {
	const (
		rate   = 600_000
		toneHz = 100_333_000.0
	)
	srv := newFakeIIODBoard(t, toneHz)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, name, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if !strings.HasPrefix(name, "iio ") {
		t.Fatalf("device name %q", name)
	}
	if err := dev.SetSampleRate(rate); err != nil {
		t.Fatal(err)
	}
	r, _ := powersweep.ParseRange("100.0M:100.9M:5k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	src, err := newPowerIQSource(ctx, dev, rate, 60*time.Millisecond, log)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w := bufio.NewWriter(&out)
	err = runPowerSweeps(ctx, src, plan, powersweep.Integration{Samples: 4 * plan.FFTSize}, powerSchedule{every: time.Second, single: true},
		w, nil, time.Now, sleepCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := srv.tuned()
	if len(got) != len(plan.Hops) {
		t.Fatalf("board saw %d tunes %v, want one per hop (%d)", len(got), got, len(plan.Hops))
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
	// 0.5 of the 12-bit full scale: about −6 dBFS (−8..−9.5 through the
	// Hann window). Read at the 16-bit scale it would be 24 dB lower (#1331).
	if bestDB < -11 || bestDB > -6 {
		t.Fatalf("loudest bin %.1f dBFS, want about −8 (the 12-bit full scale)", bestDB)
	}
}

// powerSweepIIOWithAnotherClient runs one TestPowerSweepOverIIO sweep on a
// board another client also tunes (srv.other*), and returns the CSV, the
// notes and the sweep's error.
func powerSweepIIOWithAnotherClient(t *testing.T, srv *fakeIIODBoard, plan powersweep.Plan) (csv, notes string, err error) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, _, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if err := dev.SetSampleRate(uint32(plan.SampleRateHz)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	src, err := newPowerIQSource(ctx, dev, uint32(plan.SampleRateHz), 60*time.Millisecond, log)
	if err != nil {
		t.Fatal(err)
	}
	var out, note bytes.Buffer
	w := bufio.NewWriter(&out)
	in := powersweep.Integration{Samples: 4 * plan.FFTSize, Retuned: powerRetunedNote(&note)}
	err = runPowerSweeps(ctx, src, plan, in, powerSchedule{every: time.Second, single: true}, w, nil, time.Now, sleepCtx, nil)
	return out.String(), note.String(), err
}

// TestPowerSweepOverIIOMeasuresAgainWhenAnotherClientRetunes is the #1230
// report of 18 Dec: two `power` runs on one PlutoSky, two minutes apart in
// start, each filed the other's spectra under its own frequencies (hop k of
// one matched hop k−1 of the other at 0.87-0.97 correlation; the same hop
// matched at 0.26-0.45). iiod takes a retune from every client, so nothing
// told either run. Here a second client retunes the board to 200 MHz right
// after `power` tunes it for the hop that holds the only carrier: read the
// old way, the carrier is lost. Reading the LO back after the hop, `power`
// measures the hop again and says once why.
func TestPowerSweepOverIIOMeasuresAgainWhenAnotherClientRetunes(t *testing.T) {
	const (
		rate   = 600_000
		toneHz = 100_333_000.0
	)
	r, _ := powersweep.ParseRange("100.0M:100.9M:5k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	srv := newFakeIIODBoard(t, toneHz)
	srv.otherHz, srv.otherAfterTune = 200e6, 1
	csv, notes, err := powerSweepIIOWithAnotherClient(t, srv, plan)
	if err != nil {
		t.Fatal(err)
	}
	want := []uint64{plan.Hops[0].CenterHz, plan.Hops[0].CenterHz, plan.Hops[1].CenterHz}
	if got := srv.tuned(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("board saw tunes %v, want %v: the first hop measured again", got, want)
	}
	bestDB, bestHz := -999.0, 0.0
	for _, line := range strings.Split(strings.TrimSpace(csv), "\n") {
		f := strings.Split(line, ", ")
		low, _ := strconv.ParseFloat(f[2], 64)
		step, _ := strconv.ParseFloat(f[4], 64)
		for j, v := range f[6:] {
			if db, _ := strconv.ParseFloat(v, 64); db > bestDB {
				bestDB, bestHz = db, low+float64(j)*step
			}
		}
	}
	if math.Abs(bestHz-toneHz) > plan.BinHz || bestDB < -11 {
		t.Fatalf("loudest bin %.1f dBFS at %.0f Hz, want the carrier at %.0f", bestDB, bestHz, toneHz)
	}
	if strings.Count(notes, "power: note") != 1 || !strings.Contains(notes, "tuned to 200000000 Hz") {
		t.Fatalf("notes %q, want one note naming the other client's 200 MHz", notes)
	}
}

// TestPowerSweepOverIIOStopsWhenAnotherClientKeepsRetuning: a client that
// retunes the board after every tune leaves nothing `power` can measure;
// it stops with an error that says so instead of writing the other
// program's frequencies to the CSV.
func TestPowerSweepOverIIOStopsWhenAnotherClientKeepsRetuning(t *testing.T) {
	const rate = 600_000
	r, _ := powersweep.ParseRange("100.0M:100.9M:5k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	srv := newFakeIIODBoard(t, 100_333_000)
	srv.otherHz, srv.otherEveryTune = 200e6, true
	csv, _, err := powerSweepIIOWithAnotherClient(t, srv, plan)
	if !errors.Is(err, powersweep.ErrRetuned) {
		t.Fatalf("err = %v, want powersweep.ErrRetuned", err)
	}
	if !strings.Contains(err.Error(), "give each program its own board") {
		t.Errorf("error %q does not say what to do", err)
	}
	if csv != "" {
		t.Errorf("CSV written from another program's frequencies:\n%s", csv)
	}
	if got := len(srv.tuned()); got != 3 {
		t.Errorf("board saw %d tunes, want the first hop tried 3 times", got)
	}
}

// TestPowerSweepOverIIOShowsOnlyWhatIsOnTheAir is the #1230 PlutoSky sweep of
// 16 Nov, reproduced against a board that behaves as the reporter's did:
// nothing on the air, an AD9361 DC offset about 11 dB over the noise in the
// centre bin, and a sample rate read back one hertz low. Their CSV showed a
// three-bin carrier at the centre of every hop and hop edges a hertz further
// off each time (91599999, 95199999, 98799998 …).
// TestPowerHandsThePlutoBufferBackOnExit runs the way `power` and `capture`
// leave: the stop context is cancelled, then closeSDRBounded closes the
// device, and the process exits. By then the board must have been sent CLOSE
// for the buffer the stream opened. Before #1230's fix the stream's
// connection was dropped in the middle of a transfer and the board was never
// told; its iiod then goes on sending to the dead client with the lock every
// OPEN needs held (internal/sdr/iio, endStream).
func TestPowerHandsThePlutoBufferBackOnExit(t *testing.T) {
	const rate = 600_000
	srv := newFakeIIODBoard(t, 1)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, _, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.SetSampleRate(rate); err != nil {
		t.Fatal(err)
	}
	if err := dev.SetCenterFreq(100_000_000); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	src, err := newPowerIQSource(ctx, dev, rate, 60*time.Millisecond, log)
	if err != nil {
		stop()
		t.Fatal(err)
	}
	if _, err := src.Capture(ctx, 4096); err != nil {
		stop()
		t.Fatalf("no IQ from the board: %v", err)
	}

	// runPower's deferred calls, in the order they run.
	stop()
	var warn bytes.Buffer
	closeSDRBounded(dev, sdrCloseTimeout, &warn, "power")

	srv.mu.Lock()
	opens, closes := srv.opens, srv.closes
	srv.mu.Unlock()
	if opens != 1 || closes != 1 {
		t.Errorf("the board answered %d OPEN and %d CLOSE; want one of each by the time the tool exits", opens, closes)
	}
	if warn.Len() != 0 {
		t.Errorf("closing the board warned: %s", warn.String())
	}
}

func TestPowerSweepOverIIOShowsOnlyWhatIsOnTheAir(t *testing.T) {
	const rate = 600_000
	srv := newFakeIIODBoard(t, 1) // no carrier anywhere near the sweep
	srv.truncRate = true
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, _, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if err := dev.SetSampleRate(rate); err != nil {
		t.Fatal(err)
	}
	hw, note := captureEffectiveRate(dev, rate)
	if hw != rate || note != "" {
		t.Errorf("the board reads its rate back one hertz low: effective rate %d, note %q; want %d and no note", hw, note, rate)
	}
	r, _ := powersweep.ParseRange("100.0M:100.9M:5k")
	plan, err := powersweep.NewPlan(r, float64(hw), 0.25)
	if err != nil {
		t.Fatal(err)
	}
	// A DC offset 11 dB over the noise in the centre bin (see
	// powersweep.TestSweepRemovesTunerDCLine for the arithmetic).
	srv.noise = 0.01
	srv.dc = math.Sqrt(math.Pow(10, 1.1) * 2 * srv.noise * srv.noise * 1.5 / float64(plan.FFTSize))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	src, err := newPowerIQSource(ctx, dev, rate, 60*time.Millisecond, log)
	if err != nil {
		t.Fatal(err)
	}
	sweep := func(keepDC bool) [][]float64 {
		var out bytes.Buffer
		w := bufio.NewWriter(&out)
		err := runPowerSweeps(ctx, src, plan, powersweep.Integration{Samples: 300 * plan.FFTSize, KeepDC: keepDC},
			powerSchedule{every: time.Second, single: true}, w, nil, time.Now, sleepCtx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var rows [][]float64
		for i, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			f := strings.Split(line, ", ")
			// Hop i starts i whole hops of whole bins above the range's low edge.
			wantLow := int64(math.Round(r.LowHz + float64(i*plan.HopBins)*float64(rate)/float64(plan.FFTSize)))
			if low, _ := strconv.ParseInt(f[2], 10, 64); low != wantLow {
				t.Errorf("hop %d starts at %d Hz, want %d", i, low, wantLow)
			}
			var db []float64
			for _, v := range f[6:] {
				x, _ := strconv.ParseFloat(v, 64)
				db = append(db, x)
			}
			rows = append(rows, db)
		}
		return rows
	}
	// How far the highest of a row's three centre bins stands over its median.
	centre := func(db []float64) float64 {
		srt := append([]float64(nil), db...)
		sort.Float64s(srt)
		c := len(db) / 2
		return math.Max(db[c-1], math.Max(db[c], db[c+1])) - srt[len(srt)/2]
	}
	for i, db := range sweep(true) {
		if over := centre(db); over < 8 {
			t.Fatalf("hop %d with -keep-dc: centre %.1f dB over the floor; the fixture should show the board's DC line", i, over)
		}
	}
	for i, db := range sweep(false) {
		if len(db) != plan.Hops[i].Bins {
			t.Fatalf("hop %d has %d bins, want %d", i, len(db), plan.Hops[i].Bins)
		}
		if over := centre(db); over > 1.5 {
			t.Errorf("hop %d: a centre bin stands %.1f dB over the floor with nothing on the air", i, over)
		}
	}
}

// -rtltcp, -iio and -serial pick one radio each; two at once is a mistake.
func TestOpenPowerDeviceRefusesTwoSources(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, _, err := openPowerDevice("127.0.0.1:1", "127.0.0.1:2", "", log); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := openPowerDevice("", "127.0.0.1:2", "ABC", log); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("err = %v", err)
	}
}
