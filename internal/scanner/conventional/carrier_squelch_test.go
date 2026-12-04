package conventional

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
)

// The carrier squelch of a trunked analog voice chain (issue #1408), on real
// air first: the end of a Motorola Type II analog call as the reporter's
// voice SDR heard it.

// typeIIUnkeySlice is 1 s of the #1408 reporter's voice-channel IQ at 48 kHz:
// 0.48 s of the repeater's carrier (the hang time after the last speech,
// about -18 dBFS and 580 Hz below the tuned frequency), then the empty
// channel, which holds the tuner's DC line. See testdata/README.md.
const (
	typeIIUnkeySlice = "testdata/motorola_typeii_unkey_856262k5_48k.cs16"
	// typeIIUnkeyAt is where the carrier drops in the slice, in seconds.
	typeIIUnkeyAt = 0.48
)

// squelchPoint is a CarrierSquelch's state after one chunk, at the chunk's
// end time (seconds). open is false while ok is.
type squelchPoint struct {
	t    float64
	open bool
	ok   bool
}

// squelchTrace runs a CarrierSquelch over iq in chunks.
func squelchTrace(t testing.TB, iq []complex64, rate float64, chunk int) []squelchPoint {
	t.Helper()
	sq := NewCarrierSquelch(rate)
	if sq == nil {
		t.Fatalf("no carrier squelch at %v Hz", rate)
	}
	var out []squelchPoint
	for s := 0; s+chunk <= len(iq); s += chunk {
		open, ok := sq.Process(iq[s : s+chunk])
		out = append(out, squelchPoint{t: float64(s+chunk) / rate, open: open && ok, ok: ok})
	}
	return out
}

// squelchEdges returns the times the trace opened and closed.
func squelchEdges(tr []squelchPoint) (opens, closes []float64) {
	prev := false
	for _, p := range tr {
		if p.open != prev {
			if p.open {
				opens = append(opens, p.t)
			} else {
				closes = append(closes, p.t)
			}
			prev = p.open
		}
	}
	return opens, closes
}

// On the real call ending the squelch is open on the carrier, shuts within
// 60 ms of the unkey (the look-ahead the voice chain holds its audio back
// by) and stays shut on the empty channel, at the rate the fixture is stored
// at and at the 2.4 MS/s the voice SDR ran at.
func TestCarrierSquelchOnRealTypeIIUnkey(t *testing.T) {
	slice := readCS16Fixture(t, typeIIUnkeySlice)
	cases := []struct {
		name  string
		iq    []complex64
		rate  float64
		chunk int
	}{
		{"48 kHz", slice, 48_000, 164},
		{"2.4 MS/s", dsp.NewResampler(50, 1, 16, 8.6).Process(nil, slice), 2_400_000, 8192},
	}
	for _, tc := range cases {
		tr := squelchTrace(t, tc.iq, tc.rate, tc.chunk)
		opens, closes := squelchEdges(tr)
		if len(opens) != 1 || len(closes) != 1 {
			t.Errorf("%s: opened at %v, closed at %v; want one open and one close", tc.name, opens, closes)
			continue
		}
		if opens[0] > 0.1 {
			t.Errorf("%s: opened %.0f ms into the carrier, want within 100 ms", tc.name, opens[0]*1e3)
		}
		if d := closes[0] - typeIIUnkeyAt; d < 0 || d > 0.060 {
			t.Errorf("%s: closed %.0f ms after the unkey, want 0 to 60 ms", tc.name, d*1e3)
		}
	}
}

// Why the squelch removes the tuner's DC line: on the same slice the scan
// list's meter, which has no such stage (a scan list tunes beside its
// channel, so the line is outside it), reads the empty channel well under 1.
// At -58.5 dBFS beside -56.8 dBFS of noise the line is nearly a carrier
// already; less RF gain lowers the noise and not the line. With the line
// taken out the same samples read 1, like any noise.
func TestCarrierSquelchRemovesTunerDCLine(t *testing.T) {
	slice := readCS16Fixture(t, typeIIUnkeySlice)
	empty := slice[int((typeIIUnkeyAt+0.1)*48_000):]

	plain, _ := noiseRatios(t, empty, 48_000, 164)
	_, plainMed, _ := ratioRange(plain)
	if plainMed > 0.9 {
		t.Fatalf("scan-list meter reads %.2f on the empty channel; the fixture no longer shows the DC line", plainMed)
	}

	sq := NewCarrierSquelch(48_000)
	var got []float64
	last := math.Inf(1)
	for s := 0; s+164 <= len(empty); s += 164 {
		if open, ok := sq.Process(empty[s : s+164]); ok && open {
			t.Fatalf("opened on the empty channel %.0f ms in", float64(s)/48)
		}
		if r := sq.noise.ratio(); r != last && !math.IsInf(r, 1) {
			got = append(got, r)
			last = r
		}
	}
	lo, med, _ := ratioRange(got)
	if med < 0.9 || med > 1.1 || lo < fmNoiseHoldRatio {
		t.Errorf("empty channel reads %.2f (lowest %.2f) with the DC line removed; want about 1 and never under %.1f", med, lo, fmNoiseHoldRatio)
	}
	t.Logf("empty channel: scan-list meter %.2f, carrier squelch %.2f (lowest %.2f)", plainMed, med, lo)
}

// fmTone is an FM carrier offsetHz off the stream's centre carrying a 1 kHz
// tone at ±3 kHz deviation, at amplitude amp.
func fmTone(n int, rate, offsetHz, amp float64) []complex64 {
	out := make([]complex64, n)
	for i := range out {
		tm := float64(i) / rate
		ph := 2*math.Pi*offsetHz*tm + 3*math.Sin(2*math.Pi*1000*tm)
		out[i] = complex(float32(amp*math.Cos(ph)), float32(amp*math.Sin(ph)))
	}
	return out
}

// A DC line far stronger than the noise never opens the squelch, from the
// first sample of a stream: a call that starts on an empty channel must not
// open on the tuner's own line while the tracker is still finding it. Then a
// carrier does open it, and its loss closes it, including a carrier only a
// few tens of hertz from the line (the tracker follows such a carrier a
// little, and must forget it within the look-ahead once it drops).
func TestCarrierSquelchWithStrongDCLine(t *testing.T) {
	for _, rate := range []float64{48_000, 2_400_000} {
		chunk := 164
		if rate > 48_000 {
			chunk = 8192
		}
		// White noise at sigma has 2·sigma² of power over the stream;
		// the ±8 kHz channel holds 16 kHz/rate of it.
		const sigma = 0.01
		chanNoise := 2 * sigma * sigma * 16_000 / rate
		line := complex64(complex(math.Sqrt(chanNoise*10), 0)) // 10 dB over the channel's noise
		for _, offsetHz := range []float64{700, 60, -35} {
			rng := rand.New(rand.NewSource(1408))
			n := int(rate)
			iq := whiteNoise(rng, 3*n, sigma)
			for i, s := range fmTone(n, rate, offsetHz, 0.1) {
				iq[n+i] += s
			}
			for i := range iq {
				iq[i] += line
			}
			opens, closes := squelchEdges(squelchTrace(t, iq, rate, chunk))
			if len(opens) != 1 || len(closes) != 1 {
				t.Errorf("%v Hz, carrier %+.0f Hz off: opened at %v, closed at %v; want one open and one close", rate, offsetHz, opens, closes)
				continue
			}
			if d := opens[0] - 1; d < 0 || d > 0.040 {
				t.Errorf("%v Hz, carrier %+.0f Hz off: opened %.0f ms after the carrier, want 0 to 40 ms", rate, offsetHz, d*1e3)
			}
			if d := closes[0] - 2; d < 0 || d > 0.060 {
				t.Errorf("%v Hz, carrier %+.0f Hz off: closed %.0f ms after the carrier dropped, want 0 to 60 ms", rate, offsetHz, d*1e3)
			}
		}
	}
}

// Noise alone never opens it, whatever its level, and the first reading
// comes within 100 ms of the start of a stream.
func TestCarrierSquelchNeverOpensOnNoise(t *testing.T) {
	for _, sigma := range []float64{1e-4, 0.01, 0.2} {
		rng := rand.New(rand.NewSource(7))
		tr := squelchTrace(t, whiteNoise(rng, 20*48_000, sigma), 48_000, 164)
		firstOK := -1.0
		for _, p := range tr {
			if p.ok && firstOK < 0 {
				firstOK = p.t
			}
			if p.open {
				t.Fatalf("sigma %v: opened on noise at %.2f s", sigma, p.t)
			}
		}
		if firstOK < 0 || firstOK > 0.1 {
			t.Errorf("sigma %v: first reading at %.0f ms, want within 100 ms", sigma, firstOK*1e3)
		}
	}
}

// A rate with no room for the measurement gets no squelch; the chain then
// runs ungated.
func TestCarrierSquelchNeedsRoomForTheMeasurement(t *testing.T) {
	if NewCarrierSquelch(8_000) != nil {
		t.Error("a squelch was built at 8 kHz")
	}
	if NewCarrierSquelch(0) != nil {
		t.Error("a squelch was built at rate 0")
	}
}
