package ccdecoder

import (
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/cmplx"
	"os"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	p25phase2rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestP25Phase2PipelineCarrierOffsetRealAir checks the offset the Phase 2
// pipeline reports (AFCOffsetHz: what the #815 offset WARN and the systems
// report read) on the real carrier in all nine samples/mmr captures. Each file
// is channelized from +637.5 kHz to 48 kHz by the replay down-converter, and
// the reading is compared with two estimates that do not use the carrier
// loop. The first is the centre of the carrier's power spectrum, which
// assumes nothing about the constellation; it moves with the data (20 to
// 45 Hz either way on random dibits), so it is held to 150 Hz. The second
// is data-aided and exact to a hertz, but it repeats every 375 Hz, which is
// the very error at issue, so it only refines the first. The receiver used
// to model the H-DQPSK steps as π/8 + k·π/2, and its loop ran 375 Hz above
// the carrier: +409 to +419 Hz where the spectrum is centred at +29 to
// +57 Hz. Issue #1438 subtracted that from the report; the steps are now
// modelled as the standard's ±π/4 and ±3π/4 and nothing is subtracted. The
// reading agrees with the data-aided estimate within 1 Hz on eight files and 6.5 Hz
// on mmr-s9-8 (whose last reading sits above its +36 Hz average), and each
// file decodes as many MAC messages as before.
func TestP25Phase2PipelineCarrierOffsetRealAir(t *testing.T) {
	// MAC messages each file decodes, the same with either step model.
	wantMAC := [9]int{14, 10, 14, 15, 9, 13, 15, 15, 13}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for i := range wantMAC {
		path := fmt.Sprintf("../../../samples/mmr/mmr-s9-%d.cfile", i+1)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Skipf("real-air capture not present: %v", err)
		}
		wide := make([]complex64, len(raw)/8)
		for n := range wide {
			wide[n] = complex(math.Float32frombits(binary.LittleEndian.Uint32(raw[8*n:])),
				math.Float32frombits(binary.LittleEndian.Uint32(raw[8*n+4:])))
		}
		ddc := NewDownconverterWithOffset(2_400_000, 48_000, 637_500)
		iq := ddc.Process(nil, wide)

		var dibits []uint8
		bus := events.NewBus(256)
		p, err := newP25Phase2Pipeline(PipelineOptions{
			Bus: bus, Log: log, SystemName: "mmr",
			FrequencyHz: 420_650_000, SampleRateHz: 48_000,
			System:    trunking.System{Name: "mmr", Protocol: trunking.ProtocolP25Phase2, WACN: 0xBEE00, SystemID: 0x164},
			SymbolTap: func(s []uint8, _ bool, _ int) { dibits = append(dibits, s...) },
		})
		if err != nil {
			t.Fatal(err)
		}
		pp := p.(*p25Phase2Pipeline)
		pp.cc.SetScramblerSeed(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
		for n := 0; n < len(iq); n += 655 {
			pp.Process(iq[n:min(n+655, len(iq))])
		}
		got := pp.AFCOffsetHz()
		want, blocks := p2DataAidedOffsetHz(iq, dibits)
		mac := int(pp.cc.DecodedFrames())
		bus.Close()
		centre := p2SpectralCentreHz(iq)
		t.Logf("mmr-s9-%d: AFCOffsetHz %+6.1f Hz, spectral centre %+6.1f Hz, data-aided %+6.1f Hz (%d blocks), %d MAC messages", i+1, got, centre, want, blocks, mac)
		if math.Abs(got-centre) > 150 {
			t.Errorf("mmr-s9-%d: AFCOffsetHz %+.1f Hz, the carrier's spectrum is centred at %+.1f Hz: want within 150 Hz", i+1, got, centre)
		}
		if blocks < 30 {
			t.Errorf("mmr-s9-%d: data-aided estimate used only %d blocks", i+1, blocks)
			continue
		}
		if math.Abs(got-want) > 10 {
			t.Errorf("mmr-s9-%d: AFCOffsetHz %+.1f Hz, data-aided %+.1f Hz: want within 10 Hz", i+1, got, want)
		}
		if mac < wantMAC[i] {
			t.Errorf("mmr-s9-%d: %d MAC messages, want at least %d", i+1, mac, wantMAC[i])
		}
	}
}

// p2DataAidedOffsetHz remodulates the receiver's dibits with the standard
// H-DQPSK map, aligns each 1024-sample block of iq to them (the captures have
// IQ holes, so per block), and reads the frequency from the lag-128 product of
// iq·conj(remodulated) inside the blocks that correlate. Unambiguous to
// ±187 Hz. Same estimator as the receiver package's dataAidedOffsetHz.
func p2DataAidedOffsetHz(iq []complex64, dibits []uint8) (hz float64, blocks int) {
	s := demod.ModulateHDQPSKSpec(dibits, 8, p25phase2rx.PulseSpanSymbols, p25phase2rx.RolloffAlpha)
	const blk, sub, lag = 1024, 128, 128
	w := func(i, j int) complex128 {
		return complex128(iq[i]) * cmplx.Conj(complex128(s[j]))
	}
	prev, first := 0, true
	var acc complex128
	for b0 := 0; b0+blk <= len(s); b0 += blk {
		lo, hi := prev-300, prev+300
		if first {
			lo, hi = -2000, 2000
		}
		best, bestD := 0.0, 0
		for d := lo; d <= hi; d++ {
			if b0+d < 0 || b0+d+blk > len(iq) {
				continue
			}
			var m float64
			for sb := 0; sb < blk; sb += sub {
				var z complex128
				for n := sb; n < sb+sub; n++ {
					z += w(b0+d+n, b0+n)
				}
				m += cmplx.Abs(z)
			}
			if m > best {
				best, bestD = m, d
			}
		}
		var er, es float64
		for n := 0; n < blk; n++ {
			er += real(complex128(iq[b0+bestD+n]) * cmplx.Conj(complex128(iq[b0+bestD+n])))
			es += real(complex128(s[b0+n]) * cmplx.Conj(complex128(s[b0+n])))
		}
		if best/math.Sqrt(er*es) < 0.7 {
			continue
		}
		prev, first = bestD, false
		for n := 0; n+lag < blk; n++ {
			acc += w(b0+bestD+n+lag, b0+n+lag) * cmplx.Conj(w(b0+bestD+n, b0+n))
		}
		blocks++
	}
	return cmplx.Phase(acc) * 48_000 / (2 * math.Pi * lag), blocks
}

// p2SpectralCentreHz is the frequency that halves the carrier's power within
// ±7 kHz, from an averaged Hann periodogram with the noise floor (9-11 kHz)
// taken off. It uses no symbol timing and no constellation.
func p2SpectralCentreHz(iq []complex64) float64 {
	const n = 4096
	plan := fft.New(n)
	psd := make([]float64, n)
	in := make([]complex128, n)
	out := make([]complex128, n)
	for o := 0; o+n <= len(iq); o += n / 2 {
		for i := range in {
			w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/n)
			in[i] = complex(float64(real(iq[o+i]))*w, float64(imag(iq[o+i]))*w)
		}
		for i, x := range plan.Forward(out, in) {
			psd[i] += real(x)*real(x) + imag(x)*imag(x)
		}
	}
	bin := 48_000.0 / float64(n)
	at := func(k int) float64 { return psd[((k%n)+n)%n] }
	var floor float64
	var c int
	for k := int(9000 / bin); k <= int(11000/bin); k++ {
		floor += at(k) + at(-k)
		c += 2
	}
	floor /= float64(c)
	edge := int(7000 / bin)
	var total float64
	for k := -edge; k <= edge; k++ {
		total += math.Max(at(k)-floor, 0)
	}
	var acc float64
	for k := -edge; k <= edge; k++ {
		p := math.Max(at(k)-floor, 0)
		if p > 0 && acc+p >= total/2 {
			return (float64(k) - 0.5 + (total/2-acc)/p) * bin
		}
		acc += p
	}
	return 0
}
