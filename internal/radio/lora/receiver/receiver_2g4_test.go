package receiver

import (
	"bytes"
	"context"
	"log/slog"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/lora"
	"github.com/MattCheramie/GopherTrunk/internal/storage"
)

// resampleSinc converts a fixture from inRate to outRate with a
// Blackman-windowed sinc interpolator written here, sharing nothing with
// internal/dsp, so an error in the receiver's own resamplers cannot cancel
// against the fixture's. The cutoff sits at 45 % of the lower rate.
func resampleSinc(in []complex64, inRate, outRate float64) []complex64 {
	const half = 48 // taps either side, in input samples
	n := int(float64(len(in)) * outRate / inRate)
	out := make([]complex64, n)
	fc := 0.45 * math.Min(inRate, outRate) / inRate // cycles per input sample
	for k := range out {
		x := float64(k) * inRate / outRate
		i0 := int(math.Floor(x))
		var re, im float64
		for i := i0 - half + 1; i <= i0+half; i++ {
			if i < 0 || i >= len(in) {
				continue
			}
			d := x - float64(i)
			arg := 2 * fc * d
			sinc := 1.0
			if arg != 0 {
				sinc = math.Sin(math.Pi*arg) / (math.Pi * arg)
			}
			t := d / half
			w := 0.42 + 0.5*math.Cos(math.Pi*t) + 0.08*math.Cos(2*math.Pi*t)
			h := 2 * fc * sinc * w
			re += float64(real(in[i])) * h
			im += float64(imag(in[i])) * h
		}
		out[k] = complex(float32(re), float32(im))
	}
	return out
}

// addNoise adds complex white noise of the given standard deviation per
// component.
func addNoise(in []complex64, sigma float64, rng *rand.Rand) {
	for i := range in {
		in[i] += complex(float32(sigma*rng.NormFloat64()), float32(sigma*rng.NormFloat64()))
	}
}

// runReceiver feeds iq through a receiver in 10 ms chunks and returns the
// frames it published.
func runReceiver(t *testing.T, opts Options, iq []complex64) ([]storage.LoRaFrame, *Receiver) {
	t.Helper()
	bus := events.NewBus(256)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	opts.Bus = bus
	rx, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	in := make(chan []complex64)
	go func() {
		chunk := int(opts.InputRateHz / 100)
		for off := 0; off < len(iq); off += chunk {
			in <- iq[off:min(off+chunk, len(iq))]
		}
		close(in)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := rx.Process(ctx, in); err != nil {
		t.Fatalf("Process: %v", err)
	}
	var got []storage.LoRaFrame
	for {
		select {
		case ev := <-sub.C:
			if f, ok := ev.Payload.(storage.LoRaFrame); ok {
				got = append(got, f)
			}
			continue
		default:
		}
		return got, rx
	}
}

// TestReceiver2G4AtSDRRates decodes a 2.4 GHz LoRa frame at each SX1280
// bandwidth through the production receiver, at the rates SDRs stream at
// 2.4 GHz rather than a whole multiple of the bandwidth: an ESP32-S31
// filtered to 1.25, 2 or 4 MS/s, and an ESP32-S3's 250 kS/s stream at one
// sample per chip. Each frame carries a carrier offset a 2.44 GHz link
// sees from its crystals (the SX1280 tolerates ±25 % of the bandwidth,
// datasheet Rev 3.2 section 6.2.7.1). The SF11 frames exercise the
// SX1280's reduced-rate payload, which the sub-GHz rule leaves off at
// these bandwidths.
func TestReceiver2G4AtSDRRates(t *testing.T) {
	cases := []struct {
		name   string
		bw     lora.Bandwidth
		sf     int
		inRate float64
		osf    int     // receiver's oversample (0 = default 2)
		pinSF  int     // sub-channel SF (0 = detect)
		offset float64 // sub-channel offset from the SDR centre
		cfo    float64 // carrier error on top of it
	}{
		{"S31 2 MS/s, 812.5 kHz, SF11, detected", lora.BW812, 11, 2_000_000, 0, 0, 0, +25_000},
		{"S31 1.25 MS/s, 203.125 kHz, SF10", lora.BW203, 10, 1_250_000, 0, 10, +300_000, +40_000},
		{"S31 4 MS/s, 1625 kHz, SF9", lora.BW1625, 9, 4_000_000, 0, 9, 0, -120_000},
		{"S31 2 MS/s, 406.25 kHz, SF11", lora.BW406, 11, 2_000_000, 0, 11, -450_000, -60_000},
		{"S3 250 kS/s, 203.125 kHz, SF8, one sample per chip", lora.BW203, 8, 250_000, 1, 8, 0, +15_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(c.sf)))
			pl := []byte("SX1280 " + c.name)
			const modOSF = 2
			base := lora.LoRaModulate(pl, c.sf, 1, modOSF, c.bw, true, 0x12)
			lead := make([]complex64, len(base)/4)
			base = append(append(lead, base...), make([]complex64, len(base)/4)...)
			wide := resampleSinc(base, float64(int(c.bw)*modOSF), c.inRate)
			wide = shift(wide, c.offset+c.cfo, c.inRate)
			addNoise(wide, 0.05, rng)

			got, rx := runReceiver(t, Options{
				InputRateHz: uint32(c.inRate),
				BW:          c.bw,
				Oversample:  c.osf,
				Channels: []ChannelConfig{{
					OffsetHz: c.offset, FrequencyHz: uint32(2_440_000_000 + c.offset), SF: c.pinSF, SyncWord: 0x12,
				}},
			}, wide)
			if len(got) != 1 {
				t.Fatalf("frames %d, want 1 (stats %+v)", len(got), rx.Stats())
			}
			f := got[0]
			if f.PayloadHex != hexOf(pl) || !f.CRCOK || f.SF != c.sf || f.BandwidthHz != int(c.bw) {
				t.Fatalf("frame %+v, want %q SF%d at %d Hz", f, pl, c.sf, int(c.bw))
			}
			// The carrier offset is reported in Hz at the frame's
			// bandwidth; it is estimated to a fraction of a bin.
			if bin := float64(c.bw) / float64(int(1)<<uint(c.sf)); math.Abs(f.CFOHz-c.cfo) > bin {
				t.Errorf("carrier offset %.0f Hz, want %.0f within a bin (%.0f Hz)", f.CFOHz, c.cfo, bin)
			}
		})
	}
}

// TestReceiverReportsLongInterleaving: a frame whose header names one of
// the SX1280's long-interleaving coding rates is counted once and said
// once (a WARN on the sub-channel's first), and publishes nothing; the
// ordinary frame after it still decodes. The fixture's header block is the
// legacy layout naming CR 5, followed by random chirps in place of a
// payload no one documents; whether a real SX1280's long-interleaving
// header decodes this way is not tested on hardware yet.
func TestReceiverReportsLongInterleaving(t *testing.T) {
	const (
		inRate = 2_000_000.0
		bw     = lora.BW812
		sf     = 9
		osf    = 2
	)
	// LoRaModulate encodes CR 5 as all-zero codewords, a run of identical
	// chirps that reads as a preamble, so the payload is replaced with
	// random chirps after the header block.
	li := lora.LoRaModulate(bytes.Repeat([]byte{0x5a}, 24), sf, 5, osf, bw, true, 0x12)
	sps := osf << sf
	rng := rand.New(rand.NewSource(11))
	for off := (lora.PreambleSymbols+4+lora.HeaderSymbols)*sps + sps/4; off+sps <= len(li); off += sps {
		copy(li[off:], lora.GenSymbolChirp(sf, osf, rng.Intn(1<<sf)))
	}
	pl := []byte("legacy after LI")
	ok := lora.LoRaModulate(pl, sf, 1, osf, bw, true, 0x12)
	gap := make([]complex64, 20_000)
	base := append(append(append(append(append([]complex64{}, gap...), li...), gap...), ok...), gap...)
	wide := resampleSinc(base, float64(int(bw)*osf), inRate)
	addNoise(wide, 0.05, rng)

	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	got, rx := runReceiver(t, Options{
		InputRateHz: uint32(inRate),
		BW:          bw,
		Channels:    []ChannelConfig{{FrequencyHz: 2_425_000_000, SF: sf, SyncWord: 0x12}},
		Log:         log,
	}, wide)
	if n := rx.Stats().LongInterleaving; n != 1 {
		t.Errorf("long-interleaving frames counted %d, want 1", n)
	}
	if len(got) != 1 || got[0].PayloadHex != hexOf(pl) || !got[0].CRCOK {
		t.Fatalf("published %+v, want only the ordinary frame %q", got, pl)
	}
	out := logs.String()
	if strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "long interleaving") || !strings.Contains(out, "header_cr=5") {
		t.Errorf("want one WARN naming long interleaving and header_cr=5; log:\n%s", out)
	}
}
