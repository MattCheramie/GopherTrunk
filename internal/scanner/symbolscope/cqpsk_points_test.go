package symbolscope

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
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
			if got < tc.lo || got > tc.hi {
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

// TestCQPSKPointFixtureMatchesTheEngine keeps the web test's fixture honest:
// its points are what this engine emits for the same input. Set
// GT_WRITE_SYMBOL_FIXTURE=1 to write it again.
func TestCQPSKPointFixtureMatchesTheEngine(t *testing.T) {
	const fixturePoints = 800
	es20, es10 := 20.0, 10.0
	build := func(name string, esN0 *float64) cqpskPointCase {
		var pts []complex64
		if esN0 != nil {
			pts = cqpskScopePoints(t, true, *esN0, 9000)
		} else {
			pts = cqpskScopePoints(t, false, 0, 9000)
		}
		if len(pts) < cqpskPointSkip+fixturePoints {
			t.Fatalf("%s: only %d points", name, len(pts))
		}
		c := cqpskPointCase{Name: name, EsN0dB: esN0}
		for _, p := range pts[cqpskPointSkip : cqpskPointSkip+fixturePoints] {
			// Four decimals: the web estimate moves by less than 0.01 dB.
			c.SymI = append(c.SymI, float32(math.Round(float64(real(p))*1e4)/1e4))
			c.SymQ = append(c.SymQ, float32(math.Round(float64(imag(p))*1e4)/1e4))
		}
		return c
	}
	want := cqpskPointFile{
		Note: "P25 CQPSK symbol points as the daemon's symbol scope emits them (internal/scanner/symbolscope, " +
			"TestCQPSKPointFixtureMatchesTheEngine): a synthetic pi/4-DQPSK signal in white noise at two Es/N0, and the empty channel.",
		Cases: []cqpskPointCase{
			build("es_n0_20db", &es20),
			build("es_n0_10db", &es10),
			build("noise", nil),
		},
	}

	if os.Getenv("GT_WRITE_SYMBOL_FIXTURE") != "" {
		for _, c := range want.Cases {
			pts := make([]complex64, len(c.SymI))
			for i := range c.SymI {
				pts[i] = complex(c.SymI[i], c.SymQ[i])
			}
			if !finitePoints(pts) {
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
		t.Logf("wrote %s (%d bytes)", cqpskPointFixture, len(raw))
		return
	}

	raw, err := os.ReadFile(cqpskPointFixture)
	if err != nil {
		t.Fatalf("read the web fixture: %v (GT_WRITE_SYMBOL_FIXTURE=1 writes it)", err)
	}
	var got cqpskPointFile
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("parse the web fixture: %v", err)
	}
	if len(got.Cases) != len(want.Cases) {
		t.Fatalf("fixture has %d cases, the engine gives %d", len(got.Cases), len(want.Cases))
	}
	points := func(c cqpskPointCase) []complex64 {
		out := make([]complex64, len(c.SymI))
		for i := range c.SymI {
			out[i] = complex(c.SymI[i], c.SymQ[i])
		}
		return out
	}
	for i, w := range want.Cases {
		g := got.Cases[i]
		if g.Name != w.Name || len(g.SymI) != len(w.SymI) || len(g.SymQ) != len(w.SymQ) {
			t.Errorf("case %d: fixture has %q with %d points, the engine gives %q with %d", i, g.Name, len(g.SymI), w.Name, len(w.SymI))
			continue
		}
		if !finitePoints(points(g)) {
			t.Errorf("%s: the fixture holds points that are not numbers", g.Name)
			continue
		}
		if !finitePoints(points(w)) {
			// Without the #1492 fix the engine has nothing to compare
			// the noise case with.
			t.Logf("%s: the engine's points are not finite here (issue #1492); fixture not compared", w.Name)
			continue
		}
		// Compare what the points say, not the points: float arithmetic may
		// differ in the last digit between machines.
		gr, wr := fourthMomentRatio(points(g)), fourthMomentRatio(points(w))
		if math.Abs(gr-wr) > 0.05 {
			t.Errorf("%s: fixture's fourth-moment ratio %.3f, the engine's %.3f: the fixture is stale (GT_WRITE_SYMBOL_FIXTURE=1 writes it again)", w.Name, gr, wr)
		}
	}
}
