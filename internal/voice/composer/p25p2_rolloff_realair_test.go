package composer

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	p25p2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	p25p2rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
)

// mmrPhase2Channel mixes the idle P25 Phase 2 carrier in one samples/mmr
// capture (float32 IQ at 2.4 MS/s centred on 420.0125 MHz, the carrier at
// +637.5 kHz) to 0 Hz and runs it through this chain's front end to 48 kHz.
// The nine captures are separate grabs, five with IQ holes: each runs alone.
func mmrPhase2Channel(t *testing.T, n int) []complex64 {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("../../../samples/mmr/mmr-s9-%d.cfile", n))
	if err != nil {
		t.Skipf("real-air capture not present: %v", err)
	}
	const fs = 2_400_000
	w := -2 * math.Pi * 637_500 / fs
	in := make([]complex64, len(raw)/8)
	for i := range in {
		re := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i:])))
		im := float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i+4:])))
		c, s := math.Cos(w*float64(i)), math.Sin(w*float64(i))
		in[i] = complex(float32(re*c-im*s), float32(re*s+im*c))
	}
	fe := newP25P2VoiceFrontEnd(fs, 12_500)
	var out, buf []complex64
	for i := 0; i < len(in); i += 8192 {
		buf = fe.Process(buf, in[i:min(i+8192, len(in))])
		out = append(out, buf...)
	}
	return out
}

// decodeP2Signalling runs the receiver as runP25Phase2VoiceChain builds it
// (production roll-off) and counts CRC-valid signalling bursts.
func decodeP2Signalling(iq []complex64, masks *p25p2.AirMasks) (valid, attempted int) {
	fr := p25p2.NewAirFramer()
	var rel []float32
	rx := p25p2rx.New(p25p2rx.Options{
		SampleRateHz: 48_000,
		ClockMode:    p25p2rx.ClockGardner,
		GardnerGain:  p25p2VoiceGardnerGain,
		SoftDecision: true,
		SoftSink: func(d []uint8, soft []complex64, base int) {
			rel = p25p2.SoftReliability(soft, rel)
			for _, b := range fr.ProcessSoft(d, rel, base) {
				if !b.DUID.IsSignalling() {
					continue
				}
				attempted++
				if _, ok := p25p2.DecodeAirMAC(b, masks); ok {
					valid++
				}
			}
		},
	})
	rx.ArmTimingAcquisition()
	for i := 0; i < len(iq); i += 164 {
		rx.Process(iq[i:min(i+164, len(iq))])
	}
	return valid, attempted
}

// TestP25Phase2RealAirWeakSignalRolloff pins the receive filter's roll-off on
// the real idle Phase 2 carrier in samples/mmr. White noise is added in the
// 48 kHz channel 1 dB above the channel stream's power (noise seed
// 1000*s + file, s = 1..3). Measured over the nine files on exactly these
// seeds: a 0.20 roll-off decodes 58 of 136 signalling bursts CRC-valid, 1.0
// decodes 112 of 136 (every valid one a SACCH).
func TestP25Phase2RealAirWeakSignalRolloff(t *testing.T) {
	masks := p25p2.NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	const noiseDB = 1.0
	var valid, attempted int
	for n := 1; n <= 9; n++ {
		ch := mmrPhase2Channel(t, n)
		var p float64
		for _, x := range ch {
			p += float64(real(x))*float64(real(x)) + float64(imag(x))*float64(imag(x))
		}
		sd := math.Sqrt(p / float64(len(ch)) * math.Pow(10, noiseDB/10) / 2)
		for s := int64(1); s <= 3; s++ {
			r := rand.New(rand.NewSource(1000*s + int64(n)))
			noisy := make([]complex64, len(ch))
			for i, x := range ch {
				noisy[i] = x + complex(float32(r.NormFloat64()*sd), float32(r.NormFloat64()*sd))
			}
			v, a := decodeP2Signalling(noisy, masks)
			valid += v
			attempted += a
		}
	}
	t.Logf("roll-off %.2f, noise %+.0f dB: %d of %d signalling bursts CRC-valid", p25p2rx.RolloffAlpha, noiseDB, valid, attempted)
	if valid < 85 {
		t.Errorf("%d of %d signalling bursts CRC-valid at %+.0f dB noise; the 1.0 roll-off decodes 112, the old 0.20 58",
			valid, attempted, noiseDB)
	}
}

// p2SpectrumBounds is the shape TIA-102.BBAB 4.2.1 (equation 6) gives a
// Phase 2 carrier: power relative to 0.5-1 kHz at each frequency, with the
// margin the real carrier needs. The standard gives -3.8 dB at 3 kHz,
// -7.4 dB at 4 kHz, -13.2 dB at 5 kHz and -23.2 dB at 6 kHz.
var p2SpectrumBounds = []struct{ hz, lo, hi float64 }{
	{3000, -4.5, -1.5},
	{4000, -10, -4.5},
	{5000, -17, -9},
	{6000, -27, -19},
}

// p2SpectrumShapeDB averages the power spectrum of 48 kHz channel streams
// (1024-point Hann windows, half overlap) and returns a function giving the
// power at hz relative to 0.5-1 kHz, in dB: the mean of 250 Hz windows at +hz
// and -hz.
func p2SpectrumShapeDB(chans [][]complex64) func(hz float64) float64 {
	const n = 1024
	plan := fft.New(n)
	psd := make([]float64, n)
	in := make([]complex128, n)
	out := make([]complex128, n)
	for _, ch := range chans {
		for o := 0; o+n <= len(ch); o += n / 2 {
			for i := range in {
				w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/n)
				in[i] = complex(float64(real(ch[o+i]))*w, float64(imag(ch[o+i]))*w)
			}
			for i, x := range plan.Forward(out, in) {
				psd[i] += real(x)*real(x) + imag(x)*imag(x)
			}
		}
	}
	const bin = 48_000.0 / n
	at := func(hz float64) float64 {
		var sum float64
		var c int
		for _, f := range []float64{hz, -hz} {
			for d := -125.0; d <= 125; d += bin {
				k := (int(math.Round((f+d)/bin)) + n) % n
				sum += psd[k]
				c++
			}
		}
		return sum / float64(c)
	}
	ref := (at(500) + at(1000)) / 2
	return func(hz float64) float64 { return 10 * math.Log10(at(hz)/ref) }
}

// TestP25Phase2RealAirCarrierSpectrum checks the real carrier against the
// transmit filter of TIA-102.BBAB 4.2.1 (equation 6): a raised cosine (α = 1)
// in amplitude, H(f) = (1 + cos(πf/7200))/2, 6 dB down at 3.6 kHz and zero
// at 7.2 kHz. The power spectrum is its square. Relative to 0.5-1 kHz the
// standard gives -3.8 dB at 3 kHz, -7.4 dB at 4 kHz, -13.2 dB at 5 kHz and
// -23.2 dB at 6 kHz; measured over the nine files: -3.0, -7.5, -13.3 and
// -23.3 dB. It is why the receive roll-off is not 0.20: a 0.20 filter at
// this symbol rate ends at 3.6 kHz, where the signal is 5 dB down and has
// another 3.6 kHz to run.
func TestP25Phase2RealAirCarrierSpectrum(t *testing.T) {
	var chans [][]complex64
	for f := 1; f <= 9; f++ {
		chans = append(chans, mmrPhase2Channel(t, f))
	}
	shape := p2SpectrumShapeDB(chans)
	for _, c := range p2SpectrumBounds {
		got := shape(c.hz)
		t.Logf("%.0f Hz: %.1f dB", c.hz, got)
		if got < c.lo || got > c.hi {
			t.Errorf("%.0f Hz: %.1f dB below the carrier's centre, want %.1f to %.1f (TIA-102.BBAB equation 6)", c.hz, -got, -c.hi, -c.lo)
		}
	}
}

// TestP25Phase2FixtureSpectrumMatchesRealAir holds the synthetic Phase 2
// transmitter every fixture uses (demod.ModulateP25Phase2) to the bounds the
// real carrier above meets, so a fixture tests the receiver against what it
// will hear. The 0.20 root-raised-cosine the fixtures used until the receive
// filter became 1.0 fails them: it ends at 3.6 kHz.
func TestP25Phase2FixtureSpectrumMatchesRealAir(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	dibits := make([]uint8, 60_000)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	check := func(name string, iq []complex64) (fails int) {
		shape := p2SpectrumShapeDB([][]complex64{iq})
		for _, c := range p2SpectrumBounds {
			got := shape(c.hz)
			t.Logf("%s, %.0f Hz: %.1f dB", name, c.hz, got)
			if got < c.lo || got > c.hi {
				fails++
			}
		}
		return fails
	}
	if n := check("ModulateP25Phase2", demod.ModulateP25Phase2(dibits, 8, 8)); n != 0 {
		t.Errorf("the Phase 2 fixture transmitter is outside the real carrier's spectrum at %d of %d frequencies", n, len(p2SpectrumBounds))
	}
	if n := check("RRC 0.20", demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)); n < 2 {
		t.Errorf("the old 0.20 fixture is outside the real carrier's spectrum at only %d frequencies; the check cannot tell the two apart", n)
	}
}
