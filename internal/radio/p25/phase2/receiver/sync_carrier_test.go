package receiver

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// syncRun is one pass of the voice chain's receiver over iq: soft path,
// timing acquisition armed, the framer fed from the sink and, when wired,
// handed to the receiver as its SyncFramer. It counts the CRC-valid
// signaling bursts of the MMR carrier.
type syncRun struct {
	crc, steps, reseeds int
	dibits              []uint8
	rx                  *Receiver
}

func runSync(iq []complex64, wired bool, chunk int, setup func(*Receiver)) syncRun {
	return runSyncAtRate(iq, 48_000, wired, chunk, setup)
}

// runSyncAtRate is runSync for a stream sampled at rateHz.
func runSyncAtRate(iq []complex64, rateHz float64, wired bool, chunk int, setup func(*Receiver)) syncRun {
	masks := phase2.NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	fr := phase2.NewAirFramer()
	var out syncRun
	var rel []float32
	o := Options{
		SampleRateHz: rateHz, ClockMode: ClockGardner, GardnerGain: 0.005, SoftDecision: true,
		SoftSink: func(d []uint8, s []complex64, base int) {
			out.dibits = append(out.dibits, d...)
			rel = phase2.SoftReliability(s, rel)
			for _, b := range fr.ProcessSoft(d, rel, base) {
				if !b.DUID.IsSignalling() {
					continue
				}
				if _, ok := phase2.DecodeAirMAC(b, masks); ok {
					out.crc++
				}
			}
		},
	}
	if wired {
		o.SyncFramer = fr
	}
	rx := New(o)
	rx.ArmTimingAcquisition()
	if setup != nil {
		setup(rx)
	}
	for i := 0; i < len(iq); i += chunk {
		rx.Process(iq[i:min(i+chunk, len(iq))])
	}
	out.steps, out.reseeds, out.rx = rx.CarrierSteps(), rx.CarrierReseeds(), rx
	return out
}

// syncSettleDibits is the timing acquisition's budget in dibits.
const syncSettleDibits = timingAcqSkipSymbols + timingAcqMaxWindows*timingAcqSymbols

// shiftCarrier moves iq by offHz.
func shiftCarrier(iq []complex64, offHz, fs float64) []complex64 {
	out := make([]complex64, len(iq))
	for i, x := range iq {
		s, c := math.Sincos(2 * math.Pi * offHz * float64(i) / fs)
		out[i] = x * complex(float32(c), float32(s))
	}
	return out
}

// The issue #1438 case the gated seed cannot cover, on the real MMR carrier:
// the seed has given up (no window passed its gate: a weak carrier, or one
// that keyed up after seedMaxSeconds) and left the NCO at 0 Hz, and the
// tuner is off by a multiple of a quarter turn of the symbol rate. The
// Costas loop locks k·1500 Hz off the carrier and every dibit comes out
// turned. The receive filter is wide enough (the 0.20 roll-off filter went
// with #1581) that the rotated framer decodes this clean carrier uncentered,
// so without the framer the fixture still reads 6 of 6 at every offset below
// — but the NCO stays k·1500 Hz off, wrong for the vocoder. With the framer
// the rotated S-ISCH steps the NCO onto the carrier, so it ends centered and
// still decodes (measured: 6 of 6 after a step at every offset here).
func TestSyncCarrierRecoversQuarterTurnLock(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	gaveUp := func(r *Receiver) { r.seeded = true }
	ref := runSync(iq, true, 655, nil).crc
	if ref < 5 {
		t.Fatalf("centered, the fixture decodes %d signaling bursts", ref)
	}
	for _, off := range []float64{-4500, -3000, -1500, 1500, 3000, 4500} {
		in := shiftCarrier(iq, off, 48_000)
		got := runSync(in, true, 655, gaveUp)
		without := runSync(in, false, 655, gaveUp)
		t.Logf("%+5.0f Hz: crc %d (steps %d, re-seeds %d), without the framer %d, centered %d",
			off, got.crc, got.steps, got.reseeds, without.crc, ref)
		// A re-seed waits for two windows (~130 ms of this 1.1 s fixture).
		if got.crc*2 < ref {
			t.Errorf("%+.0f Hz: %d CRC-valid signaling bursts, want at least half the %d centered", off, got.crc, ref)
		}
		if got.crc < without.crc {
			t.Errorf("%+.0f Hz: %d CRC-valid signaling bursts, %d without the framer", off, got.crc, without.crc)
		}
	}
}

// The rotated sync alone (re-seeding held off): one step at any offset the
// window estimate can place, and it lands at the same dibit and gives the
// same dibits whatever size the caller's chunks are (production chunk
// sizes; the receiver itself is not chunk-exact below about a symbol).
func TestSyncCarrierStepsOnceAtAnyChunkSize(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	noReseed := func(r *Receiver) { r.seeded, r.reseedWait = true, math.MaxInt }
	for _, off := range []float64{-3000, -1500, 1500, 3000} {
		in := shiftCarrier(iq, off, 48_000)
		var first syncRun
		for i, chunk := range []int{192, 655, 4096, len(in)} {
			got := runSync(in, true, chunk, noReseed)
			if got.steps != 1 || got.reseeds != 0 {
				t.Errorf("%+.0f Hz, chunk %d: %d steps, %d re-seeds, want one step", off, chunk, got.steps, got.reseeds)
			}
			hz, _, _ := got.rx.CarrierSeed()
			if math.Abs(hz-off) > 1 {
				t.Errorf("%+.0f Hz, chunk %d: NCO at %.0f Hz after the step", off, chunk, hz)
			}
			if i == 0 {
				first = got
				t.Logf("%+5.0f Hz: crc %d", off, got.crc)
				continue
			}
			// From the end of the timing acquisition on: before it, a
			// symbol decided on the edge can fall either way with the
			// chunking. The step comes after it.
			if string(got.dibits[syncSettleDibits:]) != string(first.dibits[syncSettleDibits:]) {
				t.Errorf("%+.0f Hz: chunk %d gives other dibits than chunk 192", off, chunk)
			}
		}
		if first.crc < 5 {
			t.Errorf("%+.0f Hz: %d CRC-valid signaling bursts after the step", off, first.crc)
		}
	}
}

// No harm: on a carrier the seed finds (on frequency, or 1 kHz off) the
// framer reports rotation 0 and the window estimate agrees with the seed, so
// nothing moves and the wired receiver gives the dibits of the unwired one.
func TestSyncCarrierLeavesASeededCarrierAlone(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	for _, off := range []float64{0, 1000, -1000} {
		in := shiftCarrier(iq, off, 48_000)
		wired, plain := runSync(in, true, 655, nil), runSync(in, false, 655, nil)
		if wired.steps != 0 || wired.reseeds != 0 {
			t.Errorf("%+.0f Hz: %d steps, %d re-seeds on a seeded carrier", off, wired.steps, wired.reseeds)
		}
		if string(wired.dibits) != string(plain.dibits) {
			t.Errorf("%+.0f Hz: the wired receiver's dibits differ from the unwired one's", off)
		}
	}
}

// On noise (white, and noise band-limited to a 25 kHz channel as a tuner
// hands it over) the framer never confirms a rotation and no window pair
// looks like a carrier: the carrier never moves.
func TestSyncCarrierNeverMovesOnNoise(t *testing.T) {
	const fs, secs = 48_000, 30
	rng := rand.New(rand.NewSource(1438))
	white := make([]complex64, fs*secs)
	for i := range white {
		white[i] = complex(float32(0.01*rng.NormFloat64()), float32(0.01*rng.NormFloat64()))
	}
	// A 12.5 kHz-wide brick of noise: the average of four samples at 48 kHz
	// first-order, twice over, is close enough to a channel filter's skirt.
	band := make([]complex64, len(white))
	for i := range band {
		var acc complex64
		for k := 0; k < 4 && i-k >= 0; k++ {
			acc += white[i-k]
		}
		band[i] = acc / 4
	}
	for name, in := range map[string][]complex64{"white": white, "band-limited": band} {
		got := runSync(in, true, 655, nil)
		if got.steps != 0 || got.reseeds != 0 {
			t.Errorf("%s noise, %d s: %d steps, %d re-seeds", name, secs, got.steps, got.reseeds)
		}
	}
}

// The simulcast two-ray channel of TestReceiverSeedRejectsMultipathBias
// biases the window estimate ~1 kHz off a 0 Hz carrier, with a modulus CV
// that passes as a carrier. The framer never locks on these random dibits,
// so the re-seed is free to act; it must not follow the biased estimate,
// because the true tuning's modulus is no worse. (Measured before the
// comparison: re-seeded to +1012 Hz, tail SER 0.63.)
func TestSyncCarrierIgnoresMultipathBias(t *testing.T) {
	const fs = 48_000.0
	tx := pseudoRandomDibits(2400, 0xC0FFEE)
	clean, _ := makeP2HDQPSKIQWithOffset(tx, 0, fs)
	base := demod.ApplyImpairments(clean, fs, demod.Impairments{Multipath: simulcastMultipath(), Seed: 1})
	var rx []uint8
	fr := phase2.NewAirFramer()
	r := New(Options{SampleRateHz: fs, ClockMode: ClockGardner, GardnerGain: 0.005, Equalizer: true,
		SyncFramer: fr,
		DibitSink:  func(d []uint8, b int) { rx = append(rx, d...); fr.Process(d, b) }})
	for i := 0; i < len(base); i += 192 {
		r.Process(base[i:min(i+192, len(base))])
	}
	if ser := bestTailSER(tx, rx, 900); ser > 0.05 || r.CarrierReseeds() != 0 {
		t.Errorf("multipath, 0 Hz: tail SER %.3f, %d re-seeds; want <= 0.05 and none", ser, r.CarrierReseeds())
	}
}

// The fence. When the gated seed fires late (here: its gate rejected the
// first windows of a noisy carrier), the framer may already hold a grid
// confirmed under the rotation the old tuning produced; read against the new
// NCO, that rotation steps the carrier a quarter turn the wrong way, and the
// next confirmed rotation steps it back. Measured on these three noise draws
// without the fence: two steps each, the first one wrong. With it: none.
func TestSyncCarrierFenceHoldsAfterTheSeed(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	var p float64
	for _, x := range iq {
		p += float64(real(x)*real(x) + imag(x)*imag(x))
	}
	p /= float64(len(iq))
	for _, c := range []struct {
		off, db float64
		seed    int64
	}{{-1500, -2, 2}, {-3000, -4, 0}, {-3000, -3, 0}} {
		sd := math.Sqrt(p * math.Pow(10, c.db/10) / 2)
		rng := rand.New(rand.NewSource(c.seed))
		in := shiftCarrier(iq, c.off, 48_000)
		for i := range in {
			in[i] += complex(float32(rng.NormFloat64()*sd), float32(rng.NormFloat64()*sd))
		}
		got := runSync(in, true, 655, nil)
		hz, measured, _ := got.rx.CarrierSeed()
		if !measured || got.steps != 0 || math.Abs(hz-c.off) > 300 {
			t.Errorf("%+.0f Hz, noise %+.0f dB (draw %d): seed %.0f Hz measured %v, %d steps; want the seed's tuning and no step",
				c.off, c.db, c.seed, hz, measured, got.steps)
		}
	}
}

// A step can come before the first tracked window ends: a carrier already up
// when the stream starts (a call joined in progress) gives the framer its
// second S-ISCH about 80 ms in, and the first window ends at 85 ms. The
// rotation names the carrier modulo the symbol rate, so at rotation 2 the
// step is +3000 or -3000 Hz, and with no window estimate the choice fell to
// whichever left the tuning nearer 0 Hz: the wrong one for any carrier more
// than 3 kHz off. The NCO then sat 6 kHz from the carrier with the framer
// still on its grid, and this fixture, 3.3 kHz low and started 800 or 1200
// samples in, decoded nothing (4 CRC-valid bursts without the framer). With
// no window yet, the step now measures the samples so far.
func TestSyncCarrierEarlyStepTakesTheCarriersSide(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	stepped := 0
	for _, off := range []float64{-3300, 3300, -2700, 2700} {
		for _, skip := range []int{0, 400, 800, 1200, 1600, 2000, 2400} {
			in := shiftCarrier(iq[skip:], off, 48_000)
			got := runSync(in, true, 327, nil)
			without := runSync(in, false, 327, nil)
			hz, measured, _ := got.rx.CarrierSeed()
			if got.steps > 0 && !measured {
				stepped++
			}
			if math.Abs(hz-off) > 1000 {
				t.Errorf("%+.0f Hz, started %d samples in: NCO at %.0f Hz (steps %d, re-seeds %d)", off, skip, hz, got.steps, got.reseeds)
			}
			if got.crc < without.crc {
				t.Errorf("%+.0f Hz, started %d samples in: %d CRC-valid signaling bursts, %d without the framer", off, skip, got.crc, without.crc)
			}
		}
	}
	if stepped == 0 {
		t.Error("no run stepped before its seed; the fixture no longer shows the case")
	}
}

// TestSyncCarrierStepsOnAnOffRateStream: a stream that is not a whole number
// of samples per symbol (a dedicated SDR at 3 or 2.048 MS/s) is resampled
// before the receiver does anything else (issue #1438). The sync step's
// blocks are counted on the resampled stream, so the quarter-turn lock is
// recovered there as at 48 kHz, and the steps do not depend on how the
// caller cuts its IQ.
func TestSyncCarrierStepsOnAnOffRateStream(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	gaveUp := func(r *Receiver) { r.seeded = true }
	for _, rate := range []float64{3_000_000.0 / 62, 2_048_000.0 / 42} {
		for _, off := range []float64{-3000, 1500, 3000} {
			ref := runSync(shiftCarrier(iq, off, 48_000), true, 655, gaveUp)
			in := atRate(shiftCarrier(iq, off, 48_000), rate)
			var first syncRun
			for i, chunk := range []int{655, 327, 4096} {
				got := runSyncAtRate(in, rate, true, chunk, gaveUp)
				t.Logf("%.1f Hz, carrier %+5.0f Hz, chunk %4d: crc %d (48 kHz: %d), steps %d, reseeds %d", rate, off, chunk, got.crc, ref.crc, got.steps, got.reseeds)
				if got.crc < ref.crc-1 {
					t.Errorf("%.1f Hz, carrier %+.0f Hz, chunk %d: %d CRC-valid signaling bursts, %d at 48 kHz", rate, off, chunk, got.crc, ref.crc)
				}
				if got.steps != ref.steps || got.reseeds != ref.reseeds {
					t.Errorf("%.1f Hz, carrier %+.0f Hz, chunk %d: %d steps and %d reseeds, %d and %d at 48 kHz", rate, off, chunk, got.steps, got.reseeds, ref.steps, ref.reseeds)
				}
				if i == 0 {
					first = got
				} else if got.steps != first.steps || got.reseeds != first.reseeds || got.crc != first.crc {
					t.Errorf("%.1f Hz, carrier %+.0f Hz: chunk %d gave crc %d, %d steps, %d reseeds; chunk 655 gave %d, %d, %d",
						rate, off, chunk, got.crc, got.steps, got.reseeds, first.crc, first.steps, first.reseeds)
				}
			}
		}
	}
}

// The step's gate is measured where the carrier will sit, lock+step, not at
// the NCO's new seed seedHz+step. Within 2 kHz of tuned, gating seedHz+step
// reads what the Costas loop already tracked as a multipath residual and
// refuses a real step, leaving the loop on its quarter-turn alias. The other
// sync tests use carriers at exactly 1500/3000/4500 Hz, where the loop sits
// ~44 Hz off and the two gate points agree; this sweeps 1500 and 3000 Hz
// ± 600, so the loop's own offset is up to 600 Hz and the points differ. With
// the seed given up and re-seeding held off, every carrier must step once and
// the loop must end on the carrier. (Measured against the seedHz+step gate:
// about half do not step, their total offset stuck at the alias.)
func TestSyncCarrierStepGatedAtCarrier(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	noReseed := func(r *Receiver) { r.seeded, r.reseedWait = true, math.MaxInt }
	for _, base := range []float64{-3000, -1500, 1500, 3000} {
		for _, d := range []float64{-600, -300, 0, 300, 600} {
			off := base + d
			in := shiftCarrier(iq, off, 48_000)
			got := runSync(in, true, 655, noReseed)
			total := got.rx.CarrierOffsetHz()
			t.Logf("%+5.0f Hz: steps %d, re-seeds %d, total offset %.0f Hz, crc %d",
				off, got.steps, got.reseeds, total, got.crc)
			if got.steps != 1 || got.reseeds != 0 {
				t.Errorf("%+.0f Hz: %d steps, %d re-seeds, want one step", off, got.steps, got.reseeds)
			}
			if math.Abs(total-off) > 300 {
				t.Errorf("%+.0f Hz: loop ends at %.0f Hz, want on the carrier", off, total)
			}
		}
	}
}

// runSyncSel is runSync with the dedicated-SDR channel select (issue #1473):
// the receiver's carrier estimate and the step's gate run through the ±selHz
// filter, so an adjacent channel is kept out of both.
func runSyncSel(iq []complex64, selHz float64, wired bool, chunk int, setup func(*Receiver)) syncRun {
	masks := phase2.NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	fr := phase2.NewAirFramer()
	var out syncRun
	var rel []float32
	o := Options{
		SampleRateHz: 48_000, ClockMode: ClockGardner, GardnerGain: 0.005,
		SoftDecision: true, ChannelSelectHz: selHz,
		SoftSink: func(d []uint8, s []complex64, base int) {
			out.dibits = append(out.dibits, d...)
			rel = phase2.SoftReliability(s, rel)
			for _, b := range fr.ProcessSoft(d, rel, base) {
				if !b.DUID.IsSignalling() {
					continue
				}
				if _, ok := phase2.DecodeAirMAC(b, masks); ok {
					out.crc++
				}
			}
		},
	}
	if wired {
		o.SyncFramer = fr
	}
	rx := New(o)
	rx.ArmTimingAcquisition()
	if setup != nil {
		setup(rx)
	}
	for i := 0; i < len(iq); i += chunk {
		rx.Process(iq[i:min(i+chunk, len(iq))])
	}
	out.steps, out.reseeds, out.rx = rx.CarrierSteps(), rx.CarrierReseeds(), rx
	return out
}

// perAxisRMS is the per-axis RMS amplitude of iq (its power split evenly
// between I and Q), for matching one carrier's power to another's.
func perAxisRMS(iq []complex64) float64 {
	var p float64
	for _, x := range iq {
		p += float64(real(x))*float64(real(x)) + float64(imag(x))*float64(imag(x))
	}
	return math.Sqrt(p / float64(len(iq)) / 2)
}

// The dedicated-SDR case the maintainer asked for, channel select and the
// framer together: a 12.5 kHz-adjacent channel's own H-DQPSK traffic is up
// from the first sample, 6 dB above, and the wanted carrier — the MMR
// carrier, the tuner 3.3 kHz off — keys up 300 ms later with its seed already
// given up (a weak or late carrier the gated seed never caught). The two
// #1473 changes make the carrier estimate and the step's gate run through the
// ±6.25 kHz select, so the neighbour reaches neither; the framer's rotated
// S-ISCH names the quarter turn, and the step (its coarse estimate and its
// gate both through the select, where the wanted carrier is) moves the NCO
// onto it.
//
// What the framer buys is the carrier itself: the signalling CRC reads at any
// rotation (the downstream framer de-rotates its own bursts), so it is the
// same with the framer and without — but only the stepped NCO leaves the
// carrier centred for the vocoder. So the test checks where the NCO ends: the
// framer steps it onto the wanted carrier (near +3300, a quarter turn named
// as +3000) and never onto the 6 dB-stronger neighbour, while a plain
// receiver with the same given-up seed leaves it at 0 Hz.
func TestSyncCarrierChannelSelectKeepsOffNeighbour(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	ref := runSync(iq, true, 655, nil).crc
	if ref < 5 {
		t.Fatalf("centered, the fixture decodes %d signaling bursts", ref)
	}
	// The wanted carrier keys up 300 ms in, 3.3 kHz off.
	wanted := keyUp(iq, 48_000, 300, 3300, 20)
	// A neighbour channel at +12.5 kHz, up for the whole stream 6 dB above
	// the wanted carrier (a close, stronger adjacent): unfiltered it
	// dominates the matched filter and the carrier estimate.
	nb, _ := makeP2HDQPSKIQWithOffset(pseudoRandomDibits(len(wanted)/8+16, 0x5EED), 12_500, 48_000)
	g := complex(float32(2*perAxisRMS(iq)/perAxisRMS(nb)), 0)
	scene := make([]complex64, len(wanted))
	copy(scene, wanted)
	for i := range scene {
		if i < len(nb) {
			scene[i] += nb[i] * g
		}
	}
	gaveUp := func(r *Receiver) { r.seeded = true }
	with := runSyncSel(scene, 6250, true, 655, gaveUp)
	framerless := runSyncSel(scene, 6250, false, 655, gaveUp)
	hz, _, _ := with.rx.CarrierSeed()
	hz0, _, _ := framerless.rx.CarrierSeed()
	t.Logf("select + framer: NCO %.0f Hz, crc %d (steps %d, re-seeds %d); select, no framer: NCO %.0f Hz, crc %d; centered %d",
		hz, with.crc, with.steps, with.reseeds, hz0, framerless.crc, ref)
	if with.steps+with.reseeds == 0 {
		t.Error("select + framer: the framer never moved the carrier")
	}
	if math.Abs(hz-3300) > 900 {
		t.Errorf("select + framer: the NCO ended at %.0f Hz, want near the wanted carrier (3300 Hz), not the neighbour", hz)
	}
	if with.crc*2 < ref {
		t.Errorf("select + framer: %d CRC-valid signaling bursts, want at least half the %d centered", with.crc, ref)
	}
	if math.Abs(hz0) > 500 {
		t.Errorf("no framer: the NCO moved to %.0f Hz from a given-up seed, want 0", hz0)
	}
}
