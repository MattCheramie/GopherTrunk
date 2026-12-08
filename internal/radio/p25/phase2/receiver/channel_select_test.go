package receiver

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// countMMRMAC runs the voice chain's receiver over iq (48 kHz) with the
// given channel select and counts the CRC-valid signaling bursts.
func countMMRMAC(iq []complex64, selectHz float64) int {
	return countMMRMACAtRate(iq, 48_000, selectHz)
}

// countMMRMACAtRate is countMMRMAC for a stream sampled at rateHz.
func countMMRMACAtRate(iq []complex64, rateHz, selectHz float64) int {
	masks := phase2.NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	fr := phase2.NewAirFramer()
	var rel []float32
	n := 0
	rx := New(Options{
		SampleRateHz: rateHz, ClockMode: ClockGardner, GardnerGain: 0.005,
		ChannelSelectHz: selectHz,
		SoftDecision:    true,
		SoftSink: func(d []uint8, s []complex64, base int) {
			rel = phase2.SoftReliability(s, rel)
			for _, b := range fr.ProcessSoft(d, rel, base) {
				if b.DUID.IsSignalling() {
					if _, ok := phase2.DecodeAirMAC(b, masks); ok {
						n++
					}
				}
			}
		},
	})
	rx.ArmTimingAcquisition()
	for i := 0; i < len(iq); i += 655 {
		rx.Process(iq[i:min(i+655, len(iq))])
	}
	return n
}

// adjacentScene builds what a dedicated SDR's decimating front end hands the
// voice receiver: the wanted carrier offHz from the tuned frequency (a tuner
// clock error), a neighbor at offHz+nbHz with nbDB of power relative to the
// wanted carrier (no neighbor when nbDB is NaN), present from leadMs of noise
// before the wanted transmitter keys up, and white noise 30 dB under the
// carrier throughout. The neighbor is H-DQPSK on random dibits, so it frames
// nothing and every CRC-valid burst counted is the wanted carrier's.
func adjacentScene(iq []complex64, leadMs int, offHz, nbHz, nbDB float64) []complex64 {
	const fs = 48_000.0
	out := keyUp(iq, fs, leadMs, offHz, 30)
	if math.IsNaN(nbDB) {
		return out
	}
	var p float64
	for _, s := range iq {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	p /= float64(len(iq))
	rng := rand.New(rand.NewSource(12_500))
	dibits := make([]uint8, len(out)/8+64)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	nb := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.2)
	var pn float64
	for _, s := range nb {
		pn += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	pn /= float64(len(nb))
	g := math.Sqrt(p / pn * math.Pow(10, nbDB/10))
	for i := range out {
		s, c := math.Sincos(2 * math.Pi * (offHz + nbHz) * float64(i) / fs)
		x := nb[i]
		re := float64(real(x))*c - float64(imag(x))*s
		im := float64(real(x))*s + float64(imag(x))*c
		out[i] += complex(float32(g*re), float32(g*im))
	}
	return out
}

// TestChannelSelectRejectsAdjacentChannelRealAir is the issue #1438
// regression for the voice chain on a dedicated SDR, on the real MMR Phase 2
// carrier. That chain's decimating front end passes everything within
// ±24 kHz, so a P25 channel 12.5 kHz away reached the receiver at full
// strength: at the wanted carrier's power it pulled the coarse carrier seed
// hundreds of Hz off (outside the Costas loop's pull-in), at +10 dB onto
// itself or the ±6 kHz clamp, and the receiver decoded none of the 24 scenes
// here. With ChannelSelectHz the seed is measured through the select and the
// stream is filtered after the seed is mixed out, so each scene decodes what
// the same scene without the neighbor decodes without the select: on center,
// with the carrier 3.3 kHz off (the error measured on the Phase 2 calls
// attached to #1438), and with the neighbor already up for 0.5 s before the
// wanted transmitter keys up. One scene in 24 decodes 4 of 6 where the
// reference decodes 6: the start-phase scatter TestChannelSelectCostsNothing
// shows without a neighbor, hence the margin of 2.
func TestChannelSelectRejectsAdjacentChannelRealAir(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	var refTotal, withTotal int
	for _, off := range []float64{0, 3300, -3300} {
		for _, nb := range []float64{12_500, -12_500} {
			for _, db := range []float64{0, 10} {
				for _, lead := range []int{0, 500} {
					ref := countMMRMAC(adjacentScene(iq, lead, off, 0, math.NaN()), 0)
					x := adjacentScene(iq, lead, off, nb, db)
					without, with := countMMRMAC(x, 0), countMMRMAC(x, 6250)
					t.Logf("carrier %+5.0f Hz, neighbor %+6.0f Hz %+3.0f dB, lead %3d ms: reference %d, no select %d, select %d",
						off, nb, db, lead, ref, without, with)
					if with < ref-2 {
						t.Errorf("carrier %+.0f Hz, neighbor %+.0f Hz %+.0f dB, lead %d ms: the select decoded %d signaling bursts, the same scene without the neighbor %d",
							off, nb, db, lead, with, ref)
					}
					refTotal += ref
					withTotal += with
				}
			}
		}
	}
	t.Logf("total: reference %d, select %d", refTotal, withTotal)
	if withTotal < refTotal-2 {
		t.Errorf("with a neighbor the select decoded %d signaling bursts in all; without the neighbor %d", withTotal, refTotal)
	}
}

// TestChannelSelectCostsNothing: with no neighbor the select decodes what the
// unselected receiver does, on center and with the carrier up to 5 kHz off
// (the seed's refinement keeps a carrier that far off inside the select
// instead of cutting its edge), summed over the transmitter keying up at
// eleven times from 0 to 500 ms into the stream. Swept every 10 ms the two
// differ at one start time in 51, by 2 bursts either way, and agree in total.
func TestChannelSelectCostsNothing(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	for _, off := range []float64{0, 1500, -1500, 3300, -3300, 5000, -5000} {
		var without, with int
		for lead := 0; lead <= 500; lead += 50 {
			x := adjacentScene(iq, lead, off, 0, math.NaN())
			without += countMMRMAC(x, 0)
			with += countMMRMAC(x, 6250)
		}
		t.Logf("carrier %+5.0f Hz: no select %d, select %d", off, without, with)
		if with < without-2 {
			t.Errorf("carrier %+.0f Hz off: the select decoded %d signaling bursts, the receiver without it %d", off, with, without)
		}
	}
}

// TestChannelSelectOnAnOffRateStream: a dedicated SDR at 3, 2.048 or 2.5 MS/s
// hands the receiver 48387, 48762 or 48077 Hz, which it resamples to 48 kHz
// first (issue #1438). The select runs on the resampled stream, so with a
// neighbor 12.5 kHz away at +10 dB, already up for 0.5 s, each rate decodes
// what the 48 kHz scene without the neighbor decodes without the select.
func TestChannelSelectOnAnOffRateStream(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	for _, rate := range []float64{3_000_000.0 / 62, 2_048_000.0 / 42, 2_500_000.0 / 52} {
		for _, off := range []float64{0, 3300} {
			for _, nb := range []float64{12_500, -12_500} {
				ref := countMMRMAC(adjacentScene(iq, 500, off, 0, math.NaN()), 0)
				x := atRate(adjacentScene(iq, 500, off, nb, 10), rate)
				without, with := countMMRMACAtRate(x, rate, 0), countMMRMACAtRate(x, rate, 6250)
				t.Logf("%.1f Hz, carrier %+5.0f Hz, neighbor %+6.0f Hz: reference %d, no select %d, select %d", rate, off, nb, ref, without, with)
				if with < ref-2 {
					t.Errorf("%.1f Hz, carrier %+.0f Hz, neighbor %+.0f Hz: the select decoded %d signaling bursts, the 48 kHz scene without the neighbor %d",
						rate, off, nb, with, ref)
				}
			}
		}
	}
}
