package receiver

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// simulcastMultipath is a near-spectral-null two-ray channel at 8 sps: main
// path plus a half-symbol (4-sample) echo at ~0.95 amplitude rotated 70° —
// the same shape the Phase 1 CQPSK issue #492 regression uses. Two
// near-equal-power overlapping transmitters (the simulcast case) produce
// exactly this deep fade, and it badly biases the sub-symbol-lag
// autocorrelation the coarse carrier seed fits (measured: ~1 kHz of spurious
// "offset" on a 0 Hz carrier).
func simulcastMultipath() []complex64 {
	return []complex64{
		complex(1, 0),
		0, 0, 0,
		complex(float32(0.95*math.Cos(70*math.Pi/180)), float32(0.95*math.Sin(70*math.Pi/180))),
	}
}

// runSeedGateReceiver feeds iq through a ClockGardner receiver in
// production-sized 192-sample chunks (so the coarse seed accumulates across
// calls) and returns the decoded dibits.
func runSeedGateReceiver(iq []complex64, equalizer bool) []uint8 {
	var rx []uint8
	r := New(Options{
		SampleRateHz: 48_000.0,
		ClockMode:    ClockGardner,
		GardnerGain:  0.005,
		Equalizer:    equalizer,
		DibitSink:    func(d []uint8, _ int) { rx = append(rx, d...) },
	})
	for i := 0; i < len(iq); i += 192 {
		end := i + 192
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[i:end])
	}
	return rx
}

// realCarrier is the H-DQPSK carrier a base station transmits, shaped by the
// standard's transmit filter (demod.ModulateP25Phase2, TIA-102.BBAB 4.2.1),
// at 48 kHz, offsetHz from the tuned frequency, with complex white noise at
// snrDB below the signal's power (+Inf for none).
func realCarrier(tx []uint8, offsetHz, snrDB float64, seed int64) []complex64 {
	const fs = 48_000.0
	iq := demod.ModulateP25Phase2(tx, 8, 8)
	var p float64
	for _, x := range iq {
		p += float64(real(x))*float64(real(x)) + float64(imag(x))*float64(imag(x))
	}
	sd := math.Sqrt(p / float64(len(iq)) / math.Pow(10, snrDB/10) / 2)
	rng := rand.New(rand.NewSource(seed))
	for n := range iq {
		ph := 2 * math.Pi * offsetHz * float64(n) / fs
		x := complex128(iq[n]) * complex(math.Cos(ph), math.Sin(ph))
		if !math.IsInf(snrDB, 1) {
			x += complex(rng.NormFloat64()*sd, rng.NormFloat64()*sd)
		}
		iq[n] = complex64(x)
	}
	return iq
}

// echoChannel is simulcastMultipath with the echo at amplitude a.
func echoChannel(a float64) []complex64 {
	ch := simulcastMultipath()
	ch[4] = complex(float32(a*math.Cos(70*math.Pi/180)), float32(a*math.Sin(70*math.Pi/180)))
	return ch
}

// TestReceiverSeedRejectsMultipathBias is the regression for the coarse
// carrier seed's multipath gate (issue #492, ported from the Phase 1 CQPSK
// path). A simulcast-like two-ray channel biases estimateCarrierSeed into a
// spurious ~1 kHz offset on a ZERO-offset carrier; an applied seed then
// tunes the NCO ~1 kHz off, beyond the Costas loop's ±SymbolRate/8 = ±750 Hz
// pull-in, so the differential decode never recovers. The gate keeps the NCO
// identity instead; the Costas loop then locks the true 0 Hz offset and the
// CMA equalizer (the opt-in issue #915 stage, exactly what this channel
// needs) opens the eye.
//
// The carrier is shaped by the standard's transmit filter. The gate used to
// be the symbols' modulus alone, set on a 0.20 root-raised-cosine fixture;
// a real carrier reads under its threshold behind this echo, the seed was
// applied, and the tail SER was 0.72.
func TestReceiverSeedRejectsMultipathBias(t *testing.T) {
	const fs = 48_000.0
	tx := pseudoRandomDibits(2400, 0xC0FFEE)
	base := demod.ApplyImpairments(realCarrier(tx, 0, math.Inf(1), 0), fs, demod.Impairments{
		Multipath: simulcastMultipath(),
		Seed:      1,
	})

	rx := runSeedGateReceiver(base, true)
	if ser := bestTailSER(tx, rx, 900); ser > 0.05 {
		t.Errorf("multipath channel, 0 Hz offset: tail SER = %.3f, want <= 0.05 (spurious coarse seed mis-tuned the NCO — issue #492 gate missing)", ser)
	}
}

// TestReceiverSeedNeverTakesTheEchoBias pins the multipath gate across the
// echo strengths the Phase 1 CQPSK seed is pinned on (0.4 to 0.95 of the
// main path, half a symbol late, 70°), on a real transmitter, at the tuned
// frequency and 400 Hz off: whatever the seed applies is the carrier's own
// offset, never the channel's ~1 kHz bias. Rejecting every window is
// allowed (the Costas loop pulls in both offsets). With the modulus gate
// alone every window passed and every case took a seed 900-1150 Hz from
// the carrier.
func TestReceiverSeedNeverTakesTheEchoBias(t *testing.T) {
	const fs = 48_000.0
	tx := pseudoRandomDibits(12000, 0xEC40)
	for _, a := range []float64{0.4, 0.5, 0.7, 0.95} {
		for _, off := range []float64{0, 400} {
			iq := demod.ApplyImpairments(realCarrier(tx, off, 20, int64(a*100)), fs, demod.Impairments{
				Multipath: echoChannel(a),
				Seed:      1,
			})
			r := New(Options{
				SampleRateHz: fs,
				ClockMode:    ClockGardner,
				GardnerGain:  0.005,
				Equalizer:    true,
				DibitSink:    func([]uint8, int) {},
			})
			for i := 0; i < len(iq); i += 192 {
				r.Process(iq[i:min(i+192, len(iq))])
			}
			hz, measured, _ := r.CarrierSeed()
			t.Logf("echo %.2f, carrier %+.0f Hz: seed %+.0f Hz (measured %v)", a, off, hz, measured)
			if measured && math.Abs(hz-off) > seedMaxResidualHz {
				t.Errorf("echo %.2f, carrier %+.0f Hz: seed %+.0f Hz, %.0f Hz from the carrier; the channel's bias was taken for a carrier offset",
					a, off, hz, math.Abs(hz-off))
			}
		}
	}
}

// TestReceiverSeedFindsARealTransmitterOffset is the no-harm pin for the
// residual gate on a real transmitter: offsets the Costas loop cannot pull
// in alone, clean and at 6 dB SNR, are seeded to within 100 Hz.
func TestReceiverSeedFindsARealTransmitterOffset(t *testing.T) {
	const fs = 48_000.0
	tx := pseudoRandomDibits(4800, 0x5EED)
	for _, off := range []float64{-3000, -1500, 1500, 3000} {
		for _, snr := range []float64{math.Inf(1), 6} {
			r := New(Options{
				SampleRateHz: fs,
				ClockMode:    ClockGardner,
				GardnerGain:  0.005,
				DibitSink:    func([]uint8, int) {},
			})
			iq := realCarrier(tx, off, snr, 3)
			for i := 0; i < len(iq); i += 192 {
				r.Process(iq[i:min(i+192, len(iq))])
			}
			hz, measured, _ := r.CarrierSeed()
			if !measured || math.Abs(hz-off) > 100 {
				t.Errorf("carrier %+.0f Hz at %v dB: seed %+.0f Hz (measured %v), want within 100 Hz", off, snr, hz, measured)
			}
		}
	}
}

// TestReceiverSeedNearTheChannelFilterEdge pins the case the residual gate
// leaves alone: a real carrier 2.5-4 kHz off, through the ±6.25 kHz filter a
// 48 kHz voice front end applies when the receiver has no select of its own.
// The filter cuts the carrier's far edge and pulls the estimate 300-680 Hz
// toward 0 Hz, which the symbols read correctly as a residual over
// seedMaxResidualHz; the seed is applied anyway, as before the gate, and the
// Costas loop takes up the rest. Gating it lost these calls (the composer's
// TestP25Phase2CarrierReadingIsTheCarriersNotTheNoiseAfterIt at +3.4 kHz).
func TestReceiverSeedNearTheChannelFilterEdge(t *testing.T) {
	const fs = 48_000.0
	tx := pseudoRandomDibits(4800, 0xED6E)
	for _, off := range []float64{2500, 3400, -3400, 4000} {
		iq := filter.NewFIR(filter.LowpassKaiser(81, 6250/fs, 8.6)).Process(nil, realCarrier(tx, off, 20, 7))
		var rx []uint8
		r := New(Options{
			SampleRateHz: fs,
			ClockMode:    ClockGardner,
			GardnerGain:  0.005,
			DibitSink:    func(d []uint8, _ int) { rx = append(rx, d...) },
		})
		for i := 0; i < len(iq); i += 192 {
			r.Process(iq[i:min(i+192, len(iq))])
		}
		hz, measured, _ := r.CarrierSeed()
		ser := bestTailSER(tx, rx, 2400)
		t.Logf("carrier %+.0f Hz: seed %+.0f Hz (measured %v), tail SER %.3f", off, hz, measured, ser)
		if !measured || math.Abs(hz-off) > 750 {
			t.Errorf("carrier %+.0f Hz: seed %+.0f Hz (measured %v), want one within the Costas loop's 750 Hz", off, hz, measured)
		}
		if ser > 0.02 {
			t.Errorf("carrier %+.0f Hz: tail SER %.3f, want <= 0.02", off, ser)
		}
	}
}

// TestReceiverSeedStillFiresOnCleanOffset is the no-harm pin for the
// multipath gate: on a clean channel carrying a genuine 1500 Hz offset —
// twice the Costas pull-in, so ONLY the coarse seed can recover it — the
// gate must accept the estimate (a true carrier offset just rotates the
// constant-modulus constellation, leaving the modulus CV low) and decode
// must stay clean. An over-tight gate would reject the seed and break
// exactly the issue #813 case the seed exists for.
func TestReceiverSeedStillFiresOnCleanOffset(t *testing.T) {
	const fs = 48_000.0
	tx := pseudoRandomDibits(2400, 0xC0FFEE)
	iq, _ := makeP2HDQPSKIQWithOffset(tx, 1500, fs)

	rx := runSeedGateReceiver(iq, true)
	if ser := bestTailSER(tx, rx, 900); ser > 0.02 {
		t.Errorf("clean channel, 1500 Hz offset: tail SER = %.3f, want <= 0.02 (multipath gate rejected a genuine carrier seed)", ser)
	}
}
