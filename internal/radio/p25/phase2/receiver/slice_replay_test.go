package receiver

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// sliceReport is what a narrowband IQ slice of a Phase 2 voice channel
// gives through the voice chain's receiver.
type sliceReport struct {
	seconds          float64
	rmsDBFS, railPct float64
	// chainHz is the rate the receiver was handed, demodHz the rate it
	// demodulated at (they differ when it resampled).
	chainHz, demodHz float64

	// The coarse carrier seed: what it measured, whether a window held a
	// carrier at all, and when in the slice it was decided.
	seedHz                    float64
	seedMeasured, seedDecided bool
	seedAtSeconds             float64
	// carrierHz is the receiver's carrier offset at the end of the slice.
	carrierHz float64

	// sisch counts S-ISCH sync words (at most 4 bit errors), firstSISCH is
	// the stream time of the first (-1: none).
	sisch      int
	firstSISCH float64
	// Bursts framed, by kind, and (with the site's identity) the
	// signalling bursts whose MAC PDU passed its CRC.
	bursts, voice, signalling, macOK int
}

// replaySlice runs iq (rateHz complex samples a second, the channel at its
// centre) through the Phase 2 voice chain's receiver, handed the stream at
// chainHz. masks, when not nil, descrambles the signalling bursts so their
// CRCs can be counted.
func replaySlice(iq []complex64, rateHz, chainHz float64, masks *phase2.AirMasks) sliceReport {
	rep := sliceReport{seconds: float64(len(iq)) / rateHz, chainHz: chainHz, firstSISCH: -1}
	var p float64
	rail := 0
	for _, s := range iq {
		re, im := float64(real(s)), float64(imag(s))
		p += re*re + im*im
		if math.Abs(re) >= 0.999 || math.Abs(im) >= 0.999 {
			rail++
		}
	}
	if len(iq) > 0 {
		rep.rmsDBFS = 10 * math.Log10(math.Max(p/float64(len(iq)), 1e-30))
		rep.railPct = 100 * float64(rail) / float64(len(iq))
	}

	// A wideband tap hands the receiver 48 kHz. A dedicated voice SDR whose
	// rate 48 kHz does not divide hands it a rate a little off that
	// (issue #1438): the 48 kHz stream is then interpolated to chainHz by
	// atRate, which shares nothing with the resampler the receiver runs.
	const tapRate = 48_000
	in := iq
	if int(math.Round(rateHz)) != tapRate {
		l, m := tapRate, int(math.Round(rateHz))
		g := gcd(l, m)
		in = dsp.NewResampler(l/g, m/g, 16, 7).Process(nil, iq)
	}
	if chainHz != tapRate {
		in = atRate(in, chainHz)
	}

	fr := phase2.NewAirFramer()
	var rel []float32
	var w uint64
	n := 0
	rx := New(Options{
		SampleRateHz: chainHz, ClockMode: ClockGardner, GardnerGain: 0.005,
		SoftDecision: true,
		SoftSink: func(d []uint8, s []complex64, base int) {
			for _, x := range d {
				w = (w<<2 | uint64(x&3)) & (1<<40 - 1)
				if n >= phase2.AirISCHDibits-1 && bits.OnesCount64(w^phase2.SISCHSync) <= 4 {
					if rep.sisch == 0 {
						rep.firstSISCH = float64(n-(phase2.AirISCHDibits-1)) / SymbolRate
					}
					rep.sisch++
				}
				n++
			}
			rel = phase2.SoftReliability(s, rel)
			for _, b := range fr.ProcessSoft(d, rel, base) {
				rep.bursts++
				switch {
				case b.DUID.IsVoice():
					rep.voice++
				case b.DUID.IsSignalling():
					rep.signalling++
					if masks != nil {
						if _, ok := phase2.DecodeAirMAC(b, masks); ok {
							rep.macOK++
						}
					}
				}
			}
		},
	})
	rx.ArmTimingAcquisition()
	for i := 0; i < len(in); i += 655 {
		rx.Process(in[i:min(i+655, len(in))])
	}
	rep.seedHz, rep.seedMeasured, rep.seedDecided = rx.CarrierSeed()
	rep.seedAtSeconds = float64(rx.CarrierSeedAtSample()) / chainHz
	rep.carrierHz = rx.CarrierOffsetHz()
	rep.demodHz = rx.DemodRateHz()
	return rep
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// TestSliceReplayReadsANarrowSliceOfAnOffCarrier pins the harness below on
// the committed MMR carrier, put into the form of the #1438 reporter's
// captures: a 25 kHz slice, receiver noise for the first 1.5 s (the chain
// starts at the grant, the transmitter keys up after it), and the carrier
// +3.4 kHz off (his uncalibrated Airspy Mini, +4.4 ppm at 770 MHz). The
// slice must come out as the 48 kHz fixture does: the carrier found, every
// sync word, and the offset read as the 3.4 kHz it is.
func TestSliceReplayReadsANarrowSliceOfAnOffCarrier(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	masks := phase2.NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	ref := replaySlice(iq, 48_000, 48_000, masks)
	if ref.sisch < 10 || ref.macOK == 0 {
		t.Fatalf("the fixture as captured: %d S-ISCH, %d CRC-valid MAC PDUs; the test needs a decodable carrier", ref.sisch, ref.macOK)
	}
	const fixtureHz = 43.9 // where the fixture's carrier sits (TestCarrierOffsetReadsTheCarrier)
	for _, offHz := range []float64{3400, -3400} {
		keyed := keyUp(iq, 48_000, 1500, offHz, 25)
		slice := dsp.NewResampler(25, 48, 16, 7).Process(nil, keyed)
		// As a wideband tap hears it (48 kHz), and as the voice chain of a
		// dedicated voice SDR at 3 MS/s does (GT_P25P2_CHAIN_RATE).
		for _, chainHz := range []float64{48_000, 3_000_000.0 / 62} {
			got := replaySlice(slice, 25_000, chainHz, masks)
			t.Logf("offset %+.0f Hz in a 25 kHz slice: %s", offHz, got.line(0))
			if got.sisch < ref.sisch-2 || got.macOK < ref.macOK-2 {
				t.Errorf("offset %+.0f Hz at %.1f Hz: %d S-ISCH and %d CRC-valid MAC PDUs, the 48 kHz fixture gives %d and %d",
					offHz, chainHz, got.sisch, got.macOK, ref.sisch, ref.macOK)
			}
			if !got.seedMeasured || math.Abs(got.carrierHz-(fixtureHz+offHz)) > 60 {
				t.Errorf("offset %+.0f Hz at %.1f Hz: carrier read %.0f Hz (seed measured %v), want %.0f",
					offHz, chainHz, got.carrierHz, got.seedMeasured, fixtureHz+offHz)
			}
			if got.seedAtSeconds < 1.5 || got.seedAtSeconds > 1.8 {
				t.Errorf("offset %+.0f Hz at %.1f Hz: carrier seed decided at %.2f s, want just after the key-up at 1.5 s",
					offHz, chainHz, got.seedAtSeconds)
			}
		}
	}
}

// line is the report as one line; freqHz, when known, adds the offset in ppm.
func (r sliceReport) line(freqHz float64) string {
	seed := "still measuring"
	switch {
	case r.seedDecided && r.seedMeasured:
		seed = fmt.Sprintf("%+.0f Hz, found %.2f s in", r.seedHz, r.seedAtSeconds)
	case r.seedDecided:
		seed = "none (no window held a carrier; the receiver stayed at 0 Hz)"
	}
	carrier := fmt.Sprintf("%+.0f Hz", r.carrierHz)
	if freqHz > 0 {
		carrier += fmt.Sprintf(" (%+.2f ppm)", r.carrierHz/freqHz*1e6)
	}
	first := "none"
	if r.firstSISCH >= 0 {
		first = fmt.Sprintf("%.2f s", r.firstSISCH)
	}
	chain := ""
	if r.chainHz != r.demodHz {
		chain = fmt.Sprintf("; receiver handed %.1f Hz, demodulated at %.1f Hz", r.chainHz, r.demodHz)
	}
	return fmt.Sprintf("%.1f s at %.1f dBFS (%.2f %% at the rail); carrier seed %s; carrier offset %s; "+
		"%d S-ISCH (first at %s); %d bursts: %d voice, %d signalling, %d CRC-valid MAC PDUs%s",
		r.seconds, r.rmsDBFS, r.railPct, seed, carrier, r.sisch, first, r.bursts, r.voice, r.signalling, r.macOK, chain)
}

// TestP25Phase2SliceReplay replays a narrowband IQ slice of a P25 Phase 2
// voice channel through the voice chain's receiver and prints what it
// found: whether the coarse carrier seed found the carrier and when, the
// carrier offset in Hz and ppm, the sync words, and the bursts by kind.
// It is the offline check for an "is my SDR's clock error the problem"
// report (issue #1438): a slice that starts before the key-up, from a
// tuner a few ppm off, must still give sync words and voice bursts.
//
//	GT_P25P2_IQ=before-voice-771.95625.cs16 GT_P25P2_RATE=25000 GT_P25P2_FREQ_HZ=771956250 \
//	  go test ./internal/radio/p25/phase2/receiver -run TestP25Phase2SliceReplay -v
//
// GT_P25P2_IQ is the slice: interleaved little-endian int16 I/Q (cs16), or
// float32 I/Q for a .cfile / .cf32 name; several files may be given,
// separated by commas. GT_P25P2_RATE is its sample rate (default 25000,
// the #1438 captures'), with the channel at the slice's centre.
// GT_P25P2_FREQ_HZ, the channel's frequency, adds the offset in ppm.
// GT_P25P2_WACN / _SYSID / _NAC (hex), the site's identity from its
// control channel, descramble the signalling so CRC-valid MAC PDUs are
// counted; without them the sync words and the framed bursts still tell
// whether the receiver found the carrier.
//
// GT_P25P2_CHAIN_RATE is the rate the receiver is handed (default 48000,
// what a wideband tap gives). The voice chain of a dedicated voice SDR
// divides the SDR rate by a whole number, so set it to replay the slice as
// such an SDR's chain hears it: 48387.1 for 3 MS/s, 48761.9 for 2.048 MS/s,
// 48076.9 for 2.5, 5 or 10 MS/s, 50000 for 1 MS/s. The counts should match
// the 48000 run's.
func TestP25Phase2SliceReplay(t *testing.T) {
	paths := os.Getenv("GT_P25P2_IQ")
	if paths == "" {
		t.Skip("set GT_P25P2_IQ to a Phase 2 voice-channel IQ slice to replay it")
	}
	rate := 25_000.0
	if s := os.Getenv("GT_P25P2_RATE"); s != "" {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v < 12_000 {
			t.Fatalf("GT_P25P2_RATE=%q: want the slice's sample rate in Hz, 12000 or more", s)
		}
		rate = v
	}
	chainHz := 48_000.0
	if s := os.Getenv("GT_P25P2_CHAIN_RATE"); s != "" {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v < 12_000 {
			t.Fatalf("GT_P25P2_CHAIN_RATE=%q: want the rate the receiver is handed in Hz, 12000 or more", s)
		}
		chainHz = v
	}
	var freq float64
	if s := os.Getenv("GT_P25P2_FREQ_HZ"); s != "" {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v <= 0 {
			t.Fatalf("GT_P25P2_FREQ_HZ=%q: want the channel's frequency in Hz", s)
		}
		freq = v
	}
	var masks *phase2.AirMasks
	if w, s, n := os.Getenv("GT_P25P2_WACN"), os.Getenv("GT_P25P2_SYSID"), os.Getenv("GT_P25P2_NAC"); w != "" || s != "" || n != "" {
		hex := func(name, v string, max uint64) uint64 {
			x, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(v), "0x"), 16, 32)
			if err != nil || x > max {
				t.Fatalf("%s=%q: want a hex value up to %X (all three of GT_P25P2_WACN, _SYSID and _NAC are needed)", name, v, max)
			}
			return x
		}
		masks = phase2.NewAirMasks(framing.PN44SeedFromIdentity(
			uint32(hex("GT_P25P2_WACN", w, 0xFFFFF)), uint16(hex("GT_P25P2_SYSID", s, 0xFFF)), uint16(hex("GT_P25P2_NAC", n, 0xFFF))))
	}
	for _, path := range strings.Split(paths, ",") {
		path = strings.TrimSpace(path)
		iq, err := readSliceIQ(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(iq) < int(rate)/2 {
			t.Fatalf("%s: %d samples, under half a second at %.0f S/s", path, len(iq), rate)
		}
		rep := replaySlice(iq, rate, chainHz, masks)
		t.Logf("%s: %s", path, rep.line(freq))
		switch {
		case rep.sisch >= 4 && rep.voice > 0:
			t.Logf("VERDICT %s: the receiver found the carrier and framed %d voice bursts", path, rep.voice)
		case rep.sisch >= 4:
			t.Logf("VERDICT %s: the receiver found the carrier (%d sync words) but framed no voice burst: the slice may hold no call, only an idle carrier", path, rep.sisch)
		case rep.seedDecided && !rep.seedMeasured:
			t.Logf("VERDICT %s: no carrier was found in the first 3 s of the slice; if a call keys up later than that, cut the slice to start nearer the key-up", path)
		default:
			t.Logf("VERDICT %s: a carrier was measured at %+.0f Hz but no sync word followed: not decodable as Phase 2 at that offset", path, rep.seedHz)
		}
	}
}

// readSliceIQ reads a headerless IQ file: float32 pairs for .cfile / .cf32 /
// .f32, int16 pairs otherwise.
func readSliceIQ(path string) ([]complex64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lower := strings.ToLower(path)
	if strings.HasSuffix(lower, ".cfile") || strings.HasSuffix(lower, ".cf32") || strings.HasSuffix(lower, ".f32") {
		iq := make([]complex64, len(raw)/8)
		for i := range iq {
			iq[i] = complex(math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i:])),
				math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i+4:])))
		}
		return iq, nil
	}
	iq := make([]complex64, len(raw)/4)
	for i := range iq {
		iq[i] = complex(float32(int16(binary.LittleEndian.Uint16(raw[4*i:])))/32768,
			float32(int16(binary.LittleEndian.Uint16(raw[4*i+2:])))/32768)
	}
	return iq, nil
}
