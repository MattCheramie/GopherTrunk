package widebandt2

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	p25phase2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	p25p2rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/wbvoice"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// p2MACCounter is a voice-chain-configured Phase 2 receiver + AirFramer
// counting CRC-valid MAC bursts with the MMR site's seed.
func p2MACCounter() (feed func([]complex64), count func() int) {
	seed := framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164)
	masks := p25phase2.NewAirMasks(seed)
	framer := p25phase2.NewAirFramer()
	nd, valid := 0, 0
	rx := p25p2rx.New(p25p2rx.Options{
		SampleRateHz: 48_000,
		ClockMode:    p25p2rx.ClockGardner,
		GardnerGain:  0.005,
		DibitSink: func(d []uint8, _ int) {
			nd += len(d)
			for _, b := range framer.Process(d, nd-len(d)) {
				if _, ok := p25phase2.DecodeAirMAC(b, masks); ok {
					valid++
				}
			}
		},
	})
	rx.ArmTimingAcquisition()
	return rx.Process, func() int { return valid }
}

// The MMR Phase 2 carrier (+637.5 kHz) through a wideband voice tap decodes
// as well on a shared tap of the engine's overlap-save bank as on the
// VirtualTuner's own DDC: CRC-valid MAC bursts summed over every file and
// start phases 0..9 within 1 %. Skipped when samples/mmr is absent.
func TestSharedTapRealAirMMRMatchesVirtualTunerDDC(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "samples", "mmr")
	if _, err := os.Stat(filepath.Join(dir, "mmr-s9-1.cfile")); err != nil {
		t.Skip("samples/mmr not present")
	}
	if testing.Short() {
		t.Skip("short")
	}
	const rate = 2_400_000.0
	const center = 420_012_500
	const f1, f2 = center + 37_500, center + 637_500
	const offset = f2 - center
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	phases := 10
	if os.Getenv("GT_OLS_ONE_PHASE") != "" {
		phases = 1
	}

	// The VirtualTuner's own path, without a provider: the tuner reports
	// the rate of a span-aware single-tap DDC at the tap offset; build that
	// bank and check the rate matches, so the reference IS the tuner's DDC.
	vt, err := wbvoice.New(wbvoice.Options{
		Serial: "wb:MMR:tap-0", Broker: iqtap.New(nopDevice{}, 0, log),
		WidebandCenterHz: center, SDRSampleRateHz: rate, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := vt.SetCenterFreq(f2); err != nil {
		t.Fatal(err)
	}
	ownDDC := func(sink tuner.SinkFunc) *tuner.DDCBank {
		b := tuner.NewDDCBankForSpan(rate, wbvoice.NarrowbandRateHz, wbvoice.GuardFrac, offset)
		if b.OutputRateHz() != vt.SampleRateExactHz() {
			t.Fatalf("reference DDC rate %.3f, the VirtualTuner reports %.3f", b.OutputRateHz(), vt.SampleRateExactHz())
		}
		if err := b.AddTap(offset, sink); err != nil {
			t.Fatal(err)
		}
		return b
	}

	var ddcTotal, sharedTotal int
	for f := 1; f <= 9; f++ {
		iq := readCFile(t, filepath.Join(dir, fmt.Sprintf("mmr-s9-%d.cfile", f)))
		iq = append(iq, make([]complex64, olsMMRPad)...)
		var ddcSum, sharedSum int
		for d := 0; d < phases; d++ {
			// Own DDC.
			feed, count := p2MACCounter()
			b := ownDDC(delayed(feed, d))
			for i := 0; i < len(iq); i += 16384 {
				b.Process(iq[i:min(i+16384, len(iq))])
			}
			ddcSum += count()

			// Shared tap on an ols engine whose own channel is the P1
			// control channel; the pump is driven here so the tap's
			// channel is drained after every chunk (no drops).
			bus := events.NewBus(4096)
			eng, err := New(Options{
				Device: newMockDevice(nil), Bus: bus, Log: log, SampleRateHz: uint32(rate), CenterFreqHz: center,
				TunerStrategy: "ols", Systems: []trunking.System{p25Phase1System("mmr1", f1)},
				Channels: []ChannelConfig{{FrequencyHz: f1, SystemName: "mmr1"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			tap, err := eng.OpenSharedTap(offset, wbvoice.NarrowbandRateHz)
			if err != nil {
				t.Fatal(err)
			}
			feed2, count2 := p2MACCounter()
			sink := delayed(feed2, d)
			for i := 0; i < len(iq); i += 16384 {
				eng.bank.Process(iq[i:min(i+16384, len(iq))])
				for len(tap.C()) > 0 {
					sink(<-tap.C())
				}
			}
			if tap.Dropped() != 0 {
				t.Fatalf("shared tap dropped %d deliveries", tap.Dropped())
			}
			tap.Close()
			bus.Close()
			sharedSum += count2()
		}
		t.Logf("mmr-s9-%d x%d: MAC-valid bursts own DDC %d, shared tap %d", f, phases, ddcSum, sharedSum)
		ddcTotal += ddcSum
		sharedTotal += sharedSum
	}
	t.Logf("TOTAL: own DDC %d, shared tap %d", ddcTotal, sharedTotal)
	if ddcTotal == 0 || float64(sharedTotal) < 0.99*float64(ddcTotal) || float64(sharedTotal) > 1.01*float64(ddcTotal) {
		t.Errorf("shared tap MAC-valid %d, own DDC %d: not within 1 %%", sharedTotal, ddcTotal)
	}
}

// nopDevice backs the VirtualTuner's broker; it is never streamed here.
type nopDevice struct{}

func (nopDevice) Info() sdr.Info             { return sdr.Info{Driver: "nop", Serial: "MMR"} }
func (nopDevice) SetCenterFreq(uint32) error { return nil }
func (nopDevice) SetSampleRate(uint32) error { return nil }
func (nopDevice) SetGain(int) error          { return nil }
func (nopDevice) SetPPM(int) error           { return nil }
func (nopDevice) SetBiasTee(bool) error      { return nil }
func (nopDevice) Close() error               { return nil }
func (nopDevice) StreamIQ(context.Context) (<-chan []complex64, error) {
	return nil, nil
}
