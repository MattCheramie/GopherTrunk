package receiver

import (
	"math"
	"math/bits"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// keyUp models a voice chain started at the grant, before the transmitter
// keys up: leadMs of receiver noise, then iq shifted by offHz (a tuner
// whose clock is off). The noise runs through the whole stream, noiseDB
// below iq's mean power.
func keyUp(iq []complex64, fs float64, leadMs int, offHz, noiseDB float64) []complex64 {
	var p float64
	for _, s := range iq {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	p /= float64(len(iq))
	sigma := math.Sqrt(p * math.Pow(10, -noiseDB/10) / 2)
	rng := rand.New(rand.NewSource(1438))
	lead := int(fs) * leadMs / 1000
	out := make([]complex64, lead+len(iq))
	for i := range out {
		var re, im float64
		if i >= lead {
			n := i - lead
			s, c := math.Sincos(2 * math.Pi * offHz * float64(n) / fs)
			x := iq[n]
			re = float64(real(x))*c - float64(imag(x))*s
			im = float64(real(x))*s + float64(imag(x))*c
		}
		out[i] = complex(float32(re+sigma*rng.NormFloat64()), float32(im+sigma*rng.NormFloat64()))
	}
	return out
}

// countSISCH runs the voice chain's receiver (ClockGardner, timing
// acquisition armed) over iq in 655-sample chunks and counts the S-ISCH
// sync words (canonical rotation, at most 4 bit errors) in its dibits.
func countSISCH(iq []complex64) (n int, rx *Receiver) {
	at, rx := findSISCH(iq, 655)
	return len(at), rx
}

// findSISCH is countSISCH in chunks of the given size, returning the dibit
// index at which each S-ISCH sync word ends.
func findSISCH(iq []complex64, chunk int) (at []int, rx *Receiver) {
	var dibits []uint8
	rx = New(Options{
		SampleRateHz: 48_000,
		ClockMode:    ClockGardner,
		GardnerGain:  0.005,
		DibitSink:    func(d []uint8, _ int) { dibits = append(dibits, d...) },
	})
	rx.ArmTimingAcquisition()
	for i := 0; i < len(iq); i += chunk {
		rx.Process(iq[i:min(i+chunk, len(iq))])
	}
	var w uint64
	for i, d := range dibits {
		w = (w<<2 | uint64(d&3)) & (1<<40 - 1)
		if i >= phase2.AirISCHDibits-1 && bits.OnesCount64(w^phase2.SISCHSync) <= 4 {
			at = append(at, i)
		}
	}
	return at, rx
}

// TestCarrierSeedWaitsForTheCarrier is the issue #1438 regression, on the
// real MMR Phase 2 carrier. A voice chain starts at the grant, and the
// transmitter keys up after it, so the receiver's first samples are noise.
// The coarse carrier seed was measured ONCE, on the first 4096 samples
// (85 ms): on noise it was rejected, the receiver settled on 0 Hz for good,
// and the Costas loop, which pulls in only ±750 Hz, could never reach the
// carrier. A tuner a few ppm off (an uncalibrated Airspy Mini read +4.4 ppm,
// +3.4 kHz at 770 MHz) then decoded nothing, while a calibrated one decoded
// every call. The seed now keeps measuring until a window holds a carrier.
func TestCarrierSeedWaitsForTheCarrier(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	ref, _ := countSISCH(iq)
	if ref < 10 {
		t.Fatalf("fixture decodes only %d S-ISCH as captured; the test needs a decodable carrier", ref)
	}
	for _, tc := range []struct {
		leadMs int
		offHz  float64
	}{
		{0, 3400},    // carrier up from the first sample: always worked
		{200, 3400},  // the field case: key-up after the grant, +4.4 ppm
		{200, -3400}, // the same error the other way
		{200, 1200},  // past the Costas loop's pull-in
		{500, 3400},  // a slow key-up
	} {
		n, rx := countSISCH(keyUp(iq, 48_000, tc.leadMs, tc.offHz, 25))
		t.Logf("lead %d ms, offset %+.0f Hz: %d of %d S-ISCH, carrier offset %.0f Hz",
			tc.leadMs, tc.offHz, n, ref, rx.CarrierOffsetHz())
		if n < ref-2 {
			t.Errorf("lead %d ms, offset %+.0f Hz: %d of %d S-ISCH, want at least %d",
				tc.leadMs, tc.offHz, n, ref, ref-2)
		}
		if hz, measured, decided := rx.CarrierSeed(); !decided || !measured || math.Abs(hz-tc.offHz) > 750 {
			t.Errorf("lead %d ms, offset %+.0f Hz: carrier seed %.0f Hz measured %v decided %v",
				tc.leadMs, tc.offHz, hz, measured, decided)
		}
	}
}

// TestCarrierOffsetReadsTheCarrier: CarrierOffsetHz is the carrier's
// offset on air, whatever offset it is received at. The MMR fixture's
// carrier sits at +43.9 Hz: its 4th-power line is at 4·43.9 + 3000 Hz
// (the ±π/4, ±3π/4 phase steps alternate the constellation every symbol)
// and its 8th-power line at 8·43.9 Hz. The receiver read it 375 Hz high
// (SymbolRate/16), the π/8 its constellation convention rotates by, which
// at 770 MHz is half a ppm of a report meant to show the SDR's ppm error
// (issue #1438).
func TestCarrierOffsetReadsTheCarrier(t *testing.T) {
	const fixtureHz = 43.9
	iq := loadCS16(t, mmrPhase2Fixture)
	for _, offHz := range []float64{0, 1500, 3400, -3400} {
		n, rx := countSISCH(keyUp(iq, 48_000, 200, offHz, 25))
		got, want := rx.CarrierOffsetHz(), fixtureHz+offHz
		t.Logf("offset %+5.0f Hz: %d S-ISCH, CarrierOffsetHz %.1f, carrier %.1f", offHz, n, got, want)
		if math.Abs(got-want) > 50 {
			t.Errorf("offset %+.0f Hz: CarrierOffsetHz = %.1f, want %.1f ± 50", offHz, got, want)
		}
	}
}

// TestTimingAcquisitionWaitsForTheCarrier: the feed-forward symbol-timing
// acquisition gave up after four windows (64 ms) without an eye, so on a
// voice chain started before the key-up it was spent on noise, and the
// Gardner loop was left to pull in on its own, which on this carrier takes
// 0.27 s and 0.99 s at two of the eight start phases (issue #1364). Windows
// with no eye no longer count, so the seed lands on the carrier at every
// phase (issue #1438).
func TestTimingAcquisitionWaitsForTheCarrier(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	const leadMs, maxAcq = 200, 0.15
	stream := keyUp(iq, 48_000, leadMs, 0, 25)
	for k := 0; k < 8; k++ {
		var dibits []uint8
		rx := New(Options{SampleRateHz: 48_000, ClockMode: ClockGardner, GardnerGain: 0.005,
			DibitSink: func(d []uint8, _ int) { dibits = append(dibits, d...) }})
		rx.ArmTimingAcquisition()
		in := stream[k:]
		for i := 0; i < len(in); i += 655 {
			rx.Process(in[i:min(i+655, len(in))])
		}
		first := -1.0
		var w uint64
		for i, d := range dibits {
			w = (w<<2 | uint64(d&3)) & (1<<40 - 1)
			if i >= phase2.AirISCHDibits-1 && bits.OnesCount64(w^phase2.SISCHSync) <= 4 {
				first = float64(i-(phase2.AirISCHDibits-1))/SymbolRate - leadMs/1000.0
				break
			}
		}
		t.Logf("start phase %d: timing seeds %d, first S-ISCH %.3f s after the key-up", k, rx.TimingSeeds(), first)
		if rx.TimingSeeds() != 1 {
			t.Errorf("start phase %d: %d timing seeds, want 1 (the acquisition was spent on the noise before the key-up)",
				k, rx.TimingSeeds())
		}
		if first < 0 || first > maxAcq {
			t.Errorf("start phase %d: first S-ISCH %.3f s after the key-up, want within %.2f s", k, first, maxAcq)
		}
	}
}

// TestCarrierSeedArrivesAfterTheDeadline is the regression for a carrier
// that first holds a seedable window after seedMaxSeconds: a talker who keys
// up late, or a start too weak for the seed's gates. The receiver used to
// settle on 0 Hz for good at seedMaxSeconds, so on a tuner a few ppm off the
// whole call decoded nothing however strong the carrier became; and after
// seconds of noise the Costas loop has wandered, so even a carrier a few
// hundred Hz off could be out of its reach. It now keeps measuring, one
// window every seedRetrySeconds, and seeds on the first that holds the
// carrier. The MMR carrier runs twice here because the timing acquisition
// has given up on the noise too (timingAcqMaxIdleSeconds), so the Gardner
// loop pulls in on its own, which from some start phases takes most of one
// copy.
func TestCarrierSeedArrivesAfterTheDeadline(t *testing.T) {
	const fs, leadMs = 48_000, 3500
	iq := loadCS16(t, mmrPhase2Fixture)
	iq = append(append([]complex64(nil), iq...), iq...)
	ref, _ := countSISCH(iq)
	if ref < 20 {
		t.Fatalf("fixture decodes only %d S-ISCH as captured; the test needs a decodable carrier", ref)
	}
	for _, offHz := range []float64{3400, -3400, 1200, 300} {
		n, rx := countSISCH(keyUp(iq, fs, leadMs, offHz, 25))
		hz, measured, decided := rx.CarrierSeed()
		at := float64(rx.CarrierSeedAtSample())/fs - leadMs/1000.0
		t.Logf("offset %+5.0f Hz: %d of %d S-ISCH, seed %.0f Hz measured %v, %.3f s after the key-up",
			offHz, n, ref, hz, measured, at)
		if n < ref/2 {
			t.Errorf("offset %+.0f Hz: %d of %d S-ISCH, want at least %d", offHz, n, ref, ref/2)
		}
		if !decided || !measured || math.Abs(hz-offHz) > 750 {
			t.Errorf("offset %+.0f Hz: carrier seed %.0f Hz measured %v decided %v", offHz, hz, measured, decided)
		}
		// The first retry window wholly on the carrier ends at most one
		// retry period (0.25 s) plus one window after the key-up.
		if maxAt := 0.25 + float64(seedMinSamples)/fs; at < 0 || at > maxAt {
			t.Errorf("offset %+.0f Hz: seed applied %.3f s after the key-up, want within [0, %.3f]", offHz, at, maxAt)
		}
	}
}

// TestLateCarrierSeedOnADecodingCall: a late seed is applied even when the
// fine loop already decodes the carrier, since the loop cannot tell that
// apart from a lock SymbolRate/2 off. Applying it re-acquires the Costas
// loop; that must not cost a call that was decoding more than a burst or
// two. After the noise lead the loop sits near -1 kHz, so these offsets are
// the ones it has locked before the first retry window lands.
func TestLateCarrierSeedOnADecodingCall(t *testing.T) {
	const fs, leadMs = 48_000, 3500
	iq := loadCS16(t, mmrPhase2Fixture)
	iq = append(append([]complex64(nil), iq...), iq...)
	ref, _ := countSISCH(iq)
	for _, offHz := range []float64{-600, -900} {
		at, rx := findSISCH(keyUp(iq, fs, leadMs, offHz, 25), 655)
		hz, measured, _ := rx.CarrierSeed()
		seedDibit := int(rx.CarrierSeedAtSample() / int64(rx.sps))
		before := 0
		for _, i := range at {
			if i < seedDibit {
				before++
			}
		}
		t.Logf("offset %+.0f Hz: %d of %d S-ISCH, %d before the seed (%.0f Hz, measured %v)",
			offHz, len(at), ref, before, hz, measured)
		if !measured || math.Abs(hz-offHz) > 750 {
			t.Errorf("offset %+.0f Hz: carrier seed %.0f Hz measured %v, want it applied", offHz, hz, measured)
		}
		if before == 0 {
			t.Errorf("offset %+.0f Hz: no S-ISCH before the seed; the loop was not decoding yet", offHz)
		}
		if len(at) < ref*3/4 {
			t.Errorf("offset %+.0f Hz: %d of %d S-ISCH, want at least %d", offHz, len(at), ref, ref*3/4)
		}
	}
}

// TestCarrierSeedIsChunkSizeIndependent: the seed windows and the retry
// cadence count samples, not Process calls, so a late seed lands on the same
// sample at the same offset whatever the chunk size.
func TestCarrierSeedIsChunkSizeIndependent(t *testing.T) {
	const fs = 48_000
	iq := loadCS16(t, mmrPhase2Fixture)
	iq = append(append([]complex64(nil), iq...), iq...)
	stream := keyUp(iq, fs, 3500, 3400, 25)
	type res struct {
		n      int
		hz     float64
		sample int64
	}
	var got []res
	for _, chunk := range []int{512, 655, 16384} {
		at, rx := findSISCH(stream, chunk)
		hz, measured, _ := rx.CarrierSeed()
		t.Logf("chunk %5d: %d S-ISCH, seed %.3f Hz measured %v at sample %d", chunk, len(at), hz, measured, rx.CarrierSeedAtSample())
		if !measured {
			t.Fatalf("chunk %d: seed not measured", chunk)
		}
		got = append(got, res{len(at), hz, rx.CarrierSeedAtSample()})
	}
	for i := 1; i < len(got); i++ {
		if got[i].hz != got[0].hz || got[i].sample != got[0].sample {
			t.Errorf("seed %.3f Hz at sample %d, want %.3f Hz at sample %d as with the first chunk size",
				got[i].hz, got[i].sample, got[0].hz, got[0].sample)
		}
		if d := got[i].n - got[0].n; d < -2 || d > 2 {
			t.Errorf("%d S-ISCH, want %d ± 2 as with the first chunk size", got[i].n, got[0].n)
		}
	}
}

// TestCarrierSeedNeverSeedsOnNoise: with no carrier at all the receiver
// measures every window for seedMaxSeconds, then reports the seed decided
// but unmeasured with the NCO at 0 Hz, and keeps looking at the retry
// cadence without ever accepting a window. The noise is band-limited, as a
// channel filter leaves it, so its windows pass the coherence gate and reach
// the multipath gate.
func TestCarrierSeedNeverSeedsOnNoise(t *testing.T) {
	const fs, secs = 48_000, 20.0
	rng := rand.New(rand.NewSource(7))
	noise := make([]complex64, int(fs*secs))
	var acc complex128
	for i := range noise {
		// A one-pole low-pass: a few kHz wide at 48 kS/s.
		acc = 0.7*acc + complex(0.01*rng.NormFloat64(), 0.01*rng.NormFloat64())
		noise[i] = complex64(acc)
	}
	if _, ok := estimateCarrierSeed(noise[:seedMinSamples], fs, seedMaxLag); !ok {
		t.Fatal("test noise fails the coherence gate; it must reach the multipath gate")
	}
	rx := New(Options{SampleRateHz: fs, ClockMode: ClockGardner, DibitSink: func([]uint8, int) {}})
	half := int(fs * (seedMaxSeconds - 0.5))
	rx.Process(noise[:half])
	if _, _, decided := rx.CarrierSeed(); decided {
		t.Fatalf("seed decided after %.1f s of noise, want it still measuring", float64(half)/fs)
	}
	for i := half; i < len(noise); i += 4096 {
		rx.Process(noise[i:min(i+4096, len(noise))])
		if hz, measured, _ := rx.CarrierSeed(); measured || hz != 0 {
			t.Fatalf("after %.2f s of noise: seed %.0f Hz measured %v", float64(min(i+4096, len(noise)))/fs, hz, measured)
		}
	}
	hz, measured, decided := rx.CarrierSeed()
	if !decided || measured || hz != 0 {
		t.Fatalf("after %.1f s of noise: seed %.0f Hz measured %v decided %v, want 0 Hz / false / true",
			secs, hz, measured, decided)
	}
	if at := float64(rx.CarrierSeedAtSample()) / fs; at < seedMaxSeconds || at > seedMaxSeconds+0.1 {
		t.Errorf("CarrierSeedAtSample = %.3f s, want where seedMaxSeconds ran out", at)
	}
	rx.Reset()
	if _, _, decided := rx.CarrierSeed(); decided || rx.CarrierSeedAtSample() != 0 {
		t.Error("Reset did not re-arm the carrier seed")
	}
}
