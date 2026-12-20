package symbolscope

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/metrics"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// The web console estimates a P25 CQPSK channel's symbol SNR from the symbol
// points this engine sends (web/src/lib/signalQuality.ts, issue #1496). That
// estimate rests on two properties of the points, which only this side can
// pin, and the web test reads a fixture of the points themselves:
//
//   - on a signal they sit on one circle, so the second/fourth-moment
//     estimate tracks the channel's SNR;
//   - on an empty channel they do not: their fourth moment is about twice
//     the square of the second, which is how the web tells "no signal" from a
//     clean one. The moment formula alone reads that case as noise-free.
//
// The fixture is a few hundred points per case, written by this test when
// GT_WRITE_SYMBOL_FIXTURE is set and checked against the engine otherwise.
//
// One thing these tests have to allow for: until the equalizer fix of issue
// #1492 is in, the CQPSK receiver's equalizer overflows on an empty channel
// within seconds and every point after that is NaN (the frames carrying them
// are then dropped before they reach a client). Points that are not finite
// are left out here, so the tests hold with and without that fix; the
// fixture's noise case was written with it.
const cqpskPointFixture = "../../../web/src/lib/testdata/p25_cqpsk_symbol_points.json"

type cqpskPointCase struct {
	Name string `json:"name"`
	// EsN0dB is the channel's symbol-energy-to-noise ratio; absent for the
	// noise-only case.
	EsN0dB *float64  `json:"es_n0_db,omitempty"`
	SymI   []float32 `json:"sym_i"`
	SymQ   []float32 `json:"sym_q"`
}

type cqpskPointFile struct {
	Note  string           `json:"note"`
	Cases []cqpskPointCase `json:"cases"`
}

// cqpskScopePoints runs a π/4-DQPSK transmission (or, with signal false, the
// empty channel) in white noise through the CQPSK symbol scope and returns
// the symbol points it emits.
func cqpskScopePoints(t *testing.T, signal bool, esN0dB float64, nSym int) []complex64 {
	t.Helper()
	const sps = 10 // 48 kHz at 4800 symbols/s
	rnd := rand.New(rand.NewSource(7))
	dibits := make([]uint8, nSym)
	for i := range dibits {
		dibits[i] = uint8(rnd.Intn(4))
	}
	iq := demod.ModulatePiOver4DQPSK(dibits, sps, 8, 0.2, math.Pi/4)
	var power float64
	for _, s := range iq {
		power += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	power /= float64(len(iq))
	gain, sigma := 1.0, 0.0
	if signal {
		// Noise power in the symbol-rate bandwidth is power / (Es/N0); the
		// stream is sps times wider than that.
		sigma = math.Sqrt(power * sps / math.Pow(10, esN0dB/10) / 2)
	} else {
		gain, sigma = 0, math.Sqrt(power/2)
	}
	for i, s := range iq {
		iq[i] = complex(
			float32(float64(real(s))*gain+rnd.NormFloat64()*sigma),
			float32(float64(imag(s))*gain+rnd.NormFloat64()*sigma))
	}

	var pts []complex64
	e, err := New(Options{
		Emit: func(f Frame) {
			if len(f.SymI) != len(f.Dibits) || len(f.SymQ) != len(f.SymI) {
				return
			}
			for i := range f.SymI {
				pts = append(pts, complex(f.SymI[i], f.SymQ[i]))
			}
		},
		InRateHz:     48_000,
		Protocol:     trunking.ProtocolP25,
		DemodMode:    "cqpsk",
		FrameSymbols: 64,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for off := 0; off < len(iq); off += 4096 {
		e.Process(iq[off:min(off+4096, len(iq))])
	}
	return pts
}

// finitePoints reports whether every point is a number.
func finitePoints(pts []complex64) bool {
	for _, p := range pts {
		re, im := float64(real(p)), float64(imag(p))
		if math.IsNaN(re) || math.IsInf(re, 0) || math.IsNaN(im) || math.IsInf(im, 0) {
			return false
		}
	}
	return true
}

// webReading is the web console's reading of a window of points
// (constellationSnr in web/src/lib/signalQuality.ts): the M2M4 SNR in dB, or
// noSignal when the moments say there is no carrier under them.
func webReading(pts []complex64) (snrDB float64, noSignal bool) {
	var m2, m4 float64
	for _, p := range pts {
		pw := float64(real(p))*float64(real(p)) + float64(imag(p))*float64(imag(p))
		m2 += pw
		m4 += pw * pw
	}
	m2 /= float64(len(pts))
	m4 /= float64(len(pts))
	disc := 2*m2*m2 - m4
	if disc <= 0 {
		return 0, true
	}
	sig := math.Sqrt(disc)
	if m2-sig <= 0 {
		return 60, false
	}
	return math.Min(60, 10*math.Log10(sig/(m2-sig))), false
}

// fourthMomentRatio is E|r|⁴ / (E|r|²)²: 1 for points on one circle, 2 for
// complex Gaussian noise.
func fourthMomentRatio(pts []complex64) float64 {
	var m2, m4 float64
	for _, p := range pts {
		pw := float64(real(p))*float64(real(p)) + float64(imag(p))*float64(imag(p))
		m2 += pw
		m4 += pw * pw
	}
	m2 /= float64(len(pts))
	m4 /= float64(len(pts))
	return m4 / (m2 * m2)
}

const (
	cqpskPointSkip   = 6000 // symbols before the loops and the equalizer have settled
	cqpskPointWindow = 4000 // the web's rolling window (WINDOW_SYMBOLS)
)

// TestCQPSKPointsTrackSNROnASignal: the estimate the web makes from the
// points follows the channel, about 2 dB under its Es/N0.
func TestCQPSKPointsTrackSNROnASignal(t *testing.T) {
	for _, tc := range []struct {
		esN0, lo, hi float64
	}{
		{25, 20.5, 23.5},
		{20, 16.5, 19.5},
		{15, 12, 14.5},
		{10, 6.5, 9.5},
	} {
		pts := cqpskScopePoints(t, true, tc.esN0, 18000)
		if len(pts) < cqpskPointSkip+2*cqpskPointWindow {
			t.Fatalf("Es/N0 %v dB: only %d points", tc.esN0, len(pts))
		}
		for o := cqpskPointSkip; o+cqpskPointWindow <= len(pts); o += cqpskPointWindow {
			got := metrics.SNRM2M4Constellation(pts[o : o+cqpskPointWindow])
			if math.IsNaN(got) || got < tc.lo || got > tc.hi {
				t.Errorf("Es/N0 %v dB, window at %d: reading %.1f dB, want %.1f..%.1f", tc.esN0, o, got, tc.lo, tc.hi)
			}
		}
	}
}

// TestCQPSKPointsOnAnEmptyChannelNeverReadAsASignal: a window of the empty
// channel reads "no signal" on the web, or a figure far under the 10 dB that
// separates poor from marginal. The moment formula's own answer for noise is
// its noise-free maximum, so if a receiver change ever made noise come out on
// a circle the web would call an empty channel clean.
func TestCQPSKPointsOnAnEmptyChannelNeverReadAsASignal(t *testing.T) {
	pts := cqpskScopePoints(t, false, 0, 60000)
	if len(pts) < cqpskPointSkip+10*cqpskPointWindow {
		t.Fatalf("only %d points", len(pts))
	}
	windows, noSignal := 0, 0
	for o := cqpskPointSkip; o+cqpskPointWindow <= len(pts); o += cqpskPointWindow {
		w := pts[o : o+cqpskPointWindow]
		if !finitePoints(w) {
			continue // the #1492 overflow: these never reach a client
		}
		windows++
		snr, none := webReading(w)
		// The daemon's estimator, which a CQPSK call's SNR in History comes
		// from, must say what the web says: no measurement where the web
		// says no signal (it used to return its noise-free maximum there,
		// #1496), and the same figure elsewhere.
		goSNR := metrics.SNRM2M4Constellation(w)
		switch {
		case none && !math.IsNaN(goSNR):
			t.Errorf("window at %d: the web reads no signal but the daemon's estimator reads %.1f dB, want NaN", o, goSNR)
		case !none && math.Abs(goSNR-snr) > 1e-9:
			t.Errorf("window at %d: the daemon's estimator reads %v, the web %v", o, goSNR, snr)
		}
		if none {
			noSignal++
			continue
		}
		if snr > 0 {
			t.Errorf("window at %d: the empty channel reads %.1f dB (fourth-moment ratio %.3f), want no signal or under 0 dB",
				o, snr, fourthMomentRatio(w))
		}
	}
	t.Logf("%d finite windows of noise, %d read as no signal", windows, noSignal)
}

// The fixture's noise case cannot be checked the way its signal cases are,
// by holding one window of the engine's points to the fixture's: on an empty
// channel the receiver's output is not reproducible from machine to machine,
// and one window of it is not a measurement (issue #1518).
//
//   - Nothing holds the loops' trajectory on noise, so a last-digit difference
//     in the float arithmetic grows into different points. arm64 fuses
//     multiply-adds, which amd64 does not by default; the two runs agree up to
//     about symbol 2,000 and are unrelated after it. GOAMD64=v3 fuses them
//     too, which shows the same thing on an amd64 machine.
//   - About once every 4 s of noise (38 times in 160 s) the blind
//     equalizer's CMA step overshoots: an output of |y| ≈ 2.2 to 2.7 makes
//     μ·(|y|² − R²)·Σ|x|² larger than 2, each update then overshoots further,
//     the outputs grow over a few symbols (|y| 4.6, 6.7, 14 on one run), and
//     the #1492 guard re-seeds the taps. Such a burst puts an 800-point
//     window's fourth-moment ratio anywhere from 2 to over 200. On amd64 it
//     fell at symbol 3,284 of the old 9,000-symbol run, outside the window
//     the fixture was cut from (6,000 to 6,799); on the reporter's arm64
//     machine it fell inside it.
//   - Even without a burst, 800-point windows of the receiver's noise spread
//     with a standard deviation of about 0.1 around a median near 2.06, so
//     two windows of different runs differed by more than the 0.05 the old
//     check allowed most of the time.
//
// So the noise case is judged against the run, not against one window: it
// must hold no burst, read as no signal on the web, and sit near the median
// of the run's windows, which a burst or two cannot move.
const (
	cqpskFixturePoints = 800
	// cqpskNoiseRunSymbols is the empty-channel run the noise case is cut
	// from, and the run it is checked against: about 30 windows past
	// cqpskPointSkip.
	cqpskNoiseRunSymbols = 30000
	// cqpskBurstPowerFactor: a window whose largest point carries more than
	// this many times the window's mean power holds an equalizer overshoot.
	// Over 842 windows of noise through this receiver (amd64 and
	// GOAMD64=v3) the largest point of a window without one measured up to
	// 13.5 times the mean, and of a window with one 36 to 540 times.
	cqpskBurstPowerFactor = 20
	// cqpskNoiseRatioTolerance is how far the fixture's fourth-moment ratio
	// may sit from the engine's median one. Medians of runs on amd64 and
	// GOAMD64=v3 measured 2.05 to 2.10; a signal at 10 dB Es/N0 reads 1.25.
	cqpskNoiseRatioTolerance = 0.25
)

// peakToMeanPower is the power of the window's largest point over the
// window's mean point power.
func peakToMeanPower(w []complex64) float64 {
	var mean, peak float64
	for _, p := range w {
		pw := float64(real(p))*float64(real(p)) + float64(imag(p))*float64(imag(p))
		mean += pw
		peak = math.Max(peak, pw)
	}
	mean /= float64(len(w))
	if mean == 0 {
		return 0
	}
	return peak / mean
}

// noiseWindows cuts pts, from cqpskPointSkip on, into windows of
// cqpskFixturePoints, leaving out any window with a point that is not finite.
func noiseWindows(pts []complex64) [][]complex64 {
	var out [][]complex64
	for o := cqpskPointSkip; o+cqpskFixturePoints <= len(pts); o += cqpskFixturePoints {
		if w := pts[o : o+cqpskFixturePoints]; finitePoints(w) {
			out = append(out, w)
		}
	}
	return out
}

// medianRatio is the median of the windows' fourth-moment ratios.
func medianRatio(windows [][]complex64) float64 {
	r := make([]float64, len(windows))
	for i, w := range windows {
		r[i] = fourthMomentRatio(w)
	}
	sort.Float64s(r)
	if len(r)%2 == 1 {
		return r[len(r)/2]
	}
	return (r[len(r)/2-1] + r[len(r)/2]) / 2
}

// checkNoiseWindow reports why w is not a fair window of the engine's empty
// channel, whose median window ratio is median, or nil if it is one.
func checkNoiseWindow(w []complex64, median float64) error {
	if !finitePoints(w) {
		return fmt.Errorf("it holds points that are not numbers")
	}
	if peak := peakToMeanPower(w); peak > cqpskBurstPowerFactor {
		return fmt.Errorf("a point carries %.0f times the window's mean power: an equalizer overshoot, not a window of noise", peak)
	}
	if snr, none := webReading(w); !none {
		return fmt.Errorf("the web reads it as %.1f dB, not as no signal", snr)
	}
	if r := fourthMomentRatio(w); math.Abs(r-median) > cqpskNoiseRatioTolerance {
		return fmt.Errorf("its fourth-moment ratio is %.3f, the engine's median %.3f", r, median)
	}
	return nil
}

// cqpskNoiseRun is the engine's empty channel, cut into windows, with the
// median of their ratios.
func cqpskNoiseRun(t *testing.T) ([][]complex64, float64) {
	t.Helper()
	windows := noiseWindows(cqpskScopePoints(t, false, 0, cqpskNoiseRunSymbols))
	if len(windows) < 15 {
		// The engine's noise turned to NaN within seconds before the #1492
		// equalizer guard; it must not again.
		t.Fatalf("only %d finite windows of the engine's noise: the CQPSK receiver latches NaN on an empty channel again (issue #1492)", len(windows))
	}
	return windows, medianRatio(windows)
}

// TestCQPSKPointFixtureMatchesTheEngine keeps the web test's fixture honest:
// its signal cases are what this engine emits for the same input, and its
// noise case is a typical window of what it emits on an empty channel. Set
// GT_WRITE_SYMBOL_FIXTURE=1 to write it again.
func TestCQPSKPointFixtureMatchesTheEngine(t *testing.T) {
	es20, es10 := 20.0, 10.0
	pointCase := func(name string, esN0 *float64, pts []complex64) cqpskPointCase {
		c := cqpskPointCase{Name: name, EsN0dB: esN0}
		for _, p := range pts {
			// Four decimals: the web estimate moves by less than 0.01 dB.
			c.SymI = append(c.SymI, float32(math.Round(float64(real(p))*1e4)/1e4))
			c.SymQ = append(c.SymQ, float32(math.Round(float64(imag(p))*1e4)/1e4))
		}
		return c
	}
	signal := func(name string, esN0 *float64) cqpskPointCase {
		pts := cqpskScopePoints(t, true, *esN0, 9000)
		if len(pts) < cqpskPointSkip+cqpskFixturePoints {
			t.Fatalf("%s: only %d points", name, len(pts))
		}
		return pointCase(name, esN0, pts[cqpskPointSkip:cqpskPointSkip+cqpskFixturePoints])
	}
	points := func(c cqpskPointCase) []complex64 {
		out := make([]complex64, len(c.SymI))
		for i := range c.SymI {
			out[i] = complex(c.SymI[i], c.SymQ[i])
		}
		return out
	}
	noise, median := cqpskNoiseRun(t)

	// The fixture's noise case says "no signal" to the web. A window of 800
	// points of the engine's noise reads that way about three times in four
	// (the web itself judges 4000-symbol windows, which read that way more
	// often still); hold the engine to it being the usual reading.
	quiet := 0
	for _, w := range noise {
		if _, none := webReading(w); none {
			quiet++
		}
	}
	if 2*quiet <= len(noise) {
		t.Errorf("only %d of the engine's %d windows of noise read as no signal: the fixture's noise case is not what the web usually sees", quiet, len(noise))
	}

	if os.Getenv("GT_WRITE_SYMBOL_FIXTURE") != "" {
		// The noise case is the window of the run most like the run as a
		// whole, among the windows the check below accepts.
		best := -1
		for i, w := range noise {
			if checkNoiseWindow(w, median) != nil {
				continue
			}
			if best < 0 || math.Abs(fourthMomentRatio(w)-median) < math.Abs(fourthMomentRatio(noise[best])-median) {
				best = i
			}
		}
		if best < 0 {
			t.Fatalf("no window of the engine's noise passes the noise check (median ratio %.3f)", median)
		}
		want := cqpskPointFile{
			Note: "P25 CQPSK symbol points as the daemon's symbol scope emits them (internal/scanner/symbolscope, " +
				"TestCQPSKPointFixtureMatchesTheEngine): a synthetic pi/4-DQPSK signal in white noise at two Es/N0, and a window of the empty channel.",
			Cases: []cqpskPointCase{
				signal("es_n0_20db", &es20),
				signal("es_n0_10db", &es10),
				pointCase("noise", nil, noise[best]),
			},
		}
		for _, c := range want.Cases {
			if !finitePoints(points(c)) {
				t.Fatalf("%s: the engine's points are not finite; write the fixture on a tree with the #1492 equalizer fix", c.Name)
			}
		}
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cqpskPointFixture, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s (%d bytes); noise case: window %d of %d, ratio %.3f, the run's median %.3f",
			cqpskPointFixture, len(raw), best, len(noise), fourthMomentRatio(noise[best]), median)
		return
	}

	got := readCQPSKPointFixture(t)
	if len(got.Cases) != 3 {
		t.Fatalf("fixture has %d cases, want es_n0_20db, es_n0_10db and noise", len(got.Cases))
	}
	for i, w := range []cqpskPointCase{signal("es_n0_20db", &es20), signal("es_n0_10db", &es10)} {
		g := got.Cases[i]
		if g.Name != w.Name || len(g.SymI) != len(w.SymI) || len(g.SymQ) != len(w.SymQ) {
			t.Errorf("case %d: fixture has %q with %d points, the engine gives %q with %d", i, g.Name, len(g.SymI), w.Name, len(w.SymI))
			continue
		}
		if !finitePoints(points(g)) {
			t.Errorf("%s: the fixture holds points that are not numbers", g.Name)
			continue
		}
		// Compare what the points say, not the points: float arithmetic may
		// differ in the last digit between machines. On a signal that moves
		// the ratio by under 0.001.
		gr, wr := fourthMomentRatio(points(g)), fourthMomentRatio(points(w))
		if math.Abs(gr-wr) > 0.05 {
			t.Errorf("%s: fixture's fourth-moment ratio %.3f, the engine's %.3f: the fixture is stale (GT_WRITE_SYMBOL_FIXTURE=1 writes it again)", w.Name, gr, wr)
		}
	}
	g := got.Cases[2]
	if g.Name != "noise" || len(g.SymI) != cqpskFixturePoints || len(g.SymQ) != cqpskFixturePoints {
		t.Fatalf("case 2: fixture has %q with %d points, want noise with %d", g.Name, len(g.SymI), cqpskFixturePoints)
	}
	if err := checkNoiseWindow(points(g), median); err != nil {
		t.Errorf("noise: %v (%d windows of the engine's noise): the fixture is stale (GT_WRITE_SYMBOL_FIXTURE=1 writes it again)", err, len(noise))
	}
}

func readCQPSKPointFixture(t *testing.T) cqpskPointFile {
	t.Helper()
	raw, err := os.ReadFile(cqpskPointFixture)
	if err != nil {
		t.Fatalf("read the web fixture: %v (GT_WRITE_SYMBOL_FIXTURE=1 writes it)", err)
	}
	var f cqpskPointFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("parse the web fixture: %v", err)
	}
	return f
}

// TestCQPSKNoiseCheckRejectsWhatIsNotNoise: the noise case's check is looser
// than a point-for-point comparison, so pin that it still catches a stale
// fixture: a window of a signal written where the noise belongs, and a window
// of noise holding an equalizer overshoot like the one that failed on arm64
// (issue #1518, where the largest point was 7.96 against a mean magnitude of
// 0.67).
func TestCQPSKNoiseCheckRejectsWhatIsNotNoise(t *testing.T) {
	noise, median := cqpskNoiseRun(t)
	f := readCQPSKPointFixture(t)
	points := func(name string) []complex64 {
		for _, c := range f.Cases {
			if c.Name == name {
				out := make([]complex64, len(c.SymI))
				for i := range c.SymI {
					out[i] = complex(c.SymI[i], c.SymQ[i])
				}
				return out
			}
		}
		t.Fatalf("fixture has no case %s", name)
		return nil
	}
	if err := checkNoiseWindow(points("noise"), median); err != nil {
		t.Fatalf("the fixture's own noise case fails the check: %v", err)
	}
	for _, name := range []string{"es_n0_20db", "es_n0_10db"} {
		if checkNoiseWindow(points(name), median) == nil {
			t.Errorf("a window of %s passes as the empty channel", name)
		}
	}

	// A burst as measured: three symbols at 4.6, 6.7 and 14 times the
	// unit modulus the equalizer aims for, in an otherwise ordinary window.
	burst := append([]complex64(nil), points("noise")...)
	for i, m := range []float32{4.6, 6.7, 14} {
		burst[400+i] = complex(m*0.6, m*0.8)
	}
	if checkNoiseWindow(burst, median) == nil {
		t.Error("a window holding an equalizer overshoot passes as the empty channel")
	}
	// And the run's side of the check: bursts in the run must not move the
	// median the fixture is held to, wherever they fall. Put one into every
	// fourth window.
	moved := make([][]complex64, len(noise))
	copy(moved, noise)
	for i := 0; i < len(moved); i += 4 {
		w := append([]complex64(nil), moved[i]...)
		w[100] = complex(14, 0)
		moved[i] = w
	}
	if m := medianRatio(moved); math.Abs(m-median) > 0.1 {
		t.Errorf("bursts in a quarter of the windows move the median ratio from %.3f to %.3f", median, m)
	}
}
