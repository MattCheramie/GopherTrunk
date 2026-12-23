package receiver

import (
	"encoding/binary"
	"math"
	"math/rand"
	"os"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/ysf"
)

// realAirDNKeyup is a 1.2 s slice of the first real System Fusion capture
// (issue #1261, 23 Dec, a handheld in DN mode on 448.900 MHz, channelized to
// 48 kHz): 0.1 s of noise, the 0.3 s preamble the radio opens every
// transmission with (alternating outer symbols, a 2400 Hz tone on the
// discriminator), the header frame, then V/D mode 2 voice frames. The carrier
// is 0.3-0.5 kHz low, and the outer symbols deviate ±2.8 kHz, inner ±0.9 kHz.
const realAirDNKeyup = "testdata/ysf_issue1261_dn_keyup_448900k_48k.cs16"

func readCS16(t *testing.T, path string) []complex64 {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	iq := make([]complex64, len(raw)/4)
	for i := range iq {
		re := int16(binary.LittleEndian.Uint16(raw[i*4:]))
		im := int16(binary.LittleEndian.Uint16(raw[i*4+2:]))
		iq[i] = complex(float32(re)/32768, float32(im)/32768)
	}
	return iq
}

// TestReceiverDecodesRealAirDNKeyup pins the receiver on a real radio. It
// decoded nothing from this capture: with no symbol AGC its fixed slicer
// assumed the matched filter's output sat at the 1800 Hz deviation it was
// told, but the unit-energy matched filter has a DC gain of about 3.1 and this
// radio deviates ±2.8 kHz, so every inner symbol read as an outer one and no
// frame sync ever matched (0 of 143 in the whole capture). With the AGC it
// framed the voice but lost the header frame on a keyup from about half the
// start points: the timing loop gets no information from the preamble and
// left it on whatever phase it had on noise (the header's sync then read
// with 3-5 wrong dibits). The receiver is started here at ten sub-sample
// offsets in the noise ahead of the keyup, with the voice chain's options.
func TestReceiverDecodesRealAirDNKeyup(t *testing.T) {
	iq := readCS16(t, realAirDNKeyup)
	for off := 0; off < 10; off++ {
		framer := ysf.NewAirFramer(2)
		var fis []uint8
		var voice, clean int
		rx := New(Options{
			SampleRateHz:        48000,
			DeviationHz:         1800,
			EnableAFC:           true,
			EnableChannelFilter: true,
			DibitSink: func(d []uint8, base int) {
				for _, af := range framer.Process(d, base) {
					if !af.FICHOK {
						continue
					}
					fis = append(fis, af.FICH.FI)
					if af.FICH.FI == ysf.AirFIComms && af.FICH.DT == ysf.AirDTVDMode2 {
						for _, v := range ysf.DecodeVD2Voice(af.Payload) {
							voice++
							if v.Corrected == 0 {
								clean++
							}
						}
					}
				}
			},
		})
		rx.ArmTimingAcquisition()
		x := iq[off:]
		for i := 0; i < len(x); i += 960 {
			rx.Process(x[i:min(i+960, len(x))])
		}
		if len(fis) == 0 || fis[0] != ysf.AirFIHeader {
			t.Errorf("offset %d: frames %v, want the header (FI 0) first", off, fis)
		}
		if len(fis) < 7 {
			t.Errorf("offset %d: %d frames with a valid FICH, want 7 (the header and six voice frames)", off, len(fis))
		}
		if clean < 25 {
			t.Errorf("offset %d: %d of %d AMBE frames needed no correction, want >= 25", off, clean, voice)
		}
		if rx.PreambleSeeds() == 0 {
			t.Errorf("offset %d: the preamble never seeded the timing", off)
		}
	}
}

// TestReceiverDecodesRealAirDNKeyupHeaderInNoise pins the AGC level the
// preamble sets. The AGC's running mean|x| reads the all-outer preamble at 1.5
// times the level of balanced data, so without the reset it entered the header
// frame scaling it by two thirds, with the outer symbols on the slicer's
// inner/outer threshold: clean, the frame sync still matched, but with noise
// added the header was lost on a third or more of the draws. The keyup slice
// with white noise at 6 dB SNR in the 48 kHz stream, eight draws.
func TestReceiverDecodesRealAirDNKeyupHeaderInNoise(t *testing.T) {
	iq := readCS16(t, realAirDNKeyup)
	var p float64
	for _, s := range iq[int(0.5*48000):] {
		p += float64(real(s)*real(s) + imag(s)*imag(s))
	}
	p /= float64(len(iq) - int(0.5*48000))
	sigma := math.Sqrt(p * math.Pow(10, -6.0/10) / 2)
	headers := 0
	const draws = 8
	for seed := int64(0); seed < draws; seed++ {
		rng := rand.New(rand.NewSource(seed))
		x := make([]complex64, len(iq))
		for i, s := range iq {
			x[i] = s + complex(float32(sigma*rng.NormFloat64()), float32(sigma*rng.NormFloat64()))
		}
		framer := ysf.NewAirFramer(2)
		header := false
		rx := New(Options{
			SampleRateHz:        48000,
			DeviationHz:         1800,
			EnableAFC:           true,
			EnableChannelFilter: true,
			DibitSink: func(d []uint8, base int) {
				for _, af := range framer.Process(d, base) {
					if af.FICHOK && af.FICH.FI == ysf.AirFIHeader {
						header = true
					}
				}
			},
		})
		rx.ArmTimingAcquisition()
		for i := 0; i < len(x); i += 960 {
			rx.Process(x[i:min(i+960, len(x))])
		}
		if header {
			headers++
		}
	}
	if headers < draws {
		t.Errorf("header frame decoded in %d of %d noisy draws, want all", headers, draws)
	}
}
