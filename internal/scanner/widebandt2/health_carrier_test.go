package widebandt2

import (
	"context"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	p25phase1 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// p25CCDibits is a P25 Phase 1 control channel: repeats × (frame sync, NID,
// one trellis-coded TSBK with its status symbols, a short idle gap).
func p25CCDibits(nac uint16, repeats int) []uint8 {
	frame := append([]uint8{}, p25phase1.FrameSyncWord[:]...)
	nid := p25phase1.EncodeNIDBits(nac, p25phase1.DUIDTrunkingSignaling)
	for i := 0; i < 32; i++ {
		frame = append(frame, (nid[2*i]<<1)|nid[2*i+1])
	}
	frame = append(frame, p25phase1.EncodeTSBKChannel(p25phase1.AssembleTSBK(p25phase1.TSBK{
		LB: true, Opcode: p25phase1.OpRFSSStatusBroadcast, Payload: [8]byte{9, 0x01, 0x23, 4, 7},
	}))...)
	frame = p25phase1.InjectControlStatusSymbols(frame)
	var out []uint8
	for i := 0; i < 200; i++ {
		out = append(out, uint8(i&3))
	}
	for r := 0; r < repeats; r++ {
		out = append(out, frame...)
		for i := 0; i < 50; i++ {
			out = append(out, uint8(i&3))
		}
	}
	return out
}

// TestChannelHealthReportsCarrierAndSymbolTiming: a wideband dongle whose
// reference is +4 ppm off (issue #1438) receives its P25 control channel
// 617 Hz high at 154.25 MHz with the symbols arriving 4 ppm fast. The
// channel's health must carry both, through the real pump, so the daemon
// can say which SDR is off before any call is granted. Before this the
// wideband path reported no carrier offset for a control channel at all
// outside its lock line.
func TestChannelHealthReportsCarrierAndSymbolTiming(t *testing.T) {
	const (
		rateHz       = 48_000.0
		centerHz     = 154_250_000
		chunkSamples = 4800 // 100 ms
		clockPPM     = 4.0
		offHz        = clockPPM * 154.25
	)
	iq := demod.ModulateP25C4FM(p25CCDibits(0x293, 260), rateHz, 1800) // about 11 s
	iq = dsp.NewNCO(-offHz, rateHz).Mix(nil, demod.OffRate(iq, clockPPM))
	dev := newMockDevice(chunkComplex(iq, chunkSamples))

	bus := events.NewBus(4096)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	go func() {
		for range sub.C { //nolint:revive // drain so Publish never blocks the pump
		}
	}()
	var mu sync.Mutex
	clock := time.Unix(1_700_000_000, 0)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Duration(chunkSamples / rateHz * float64(time.Second)))
		return clock
	}
	e, err := New(Options{
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Device:       dev,
		Bus:          bus,
		Serial:       "wb-clock",
		SampleRateHz: uint32(rateHz),
		CenterFreqHz: centerHz,
		Channels:     []ChannelConfig{{FrequencyHz: centerHz, SystemName: "county"}},
		Systems:      []trunking.System{p25Phase1System("county", centerHz)},
		Now:          now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if hs := e.ChannelHealth(); len(hs) != 1 || hs[0].HasCarrier || hs[0].HasSymbolTiming {
		t.Fatalf("before any IQ: %+v, want one channel with no carrier reading", hs)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = e.Run(ctx) // returns when the mock stream closes

	hs := e.ChannelHealth()
	if len(hs) != 1 {
		t.Fatalf("ChannelHealth returned %d channels, want 1", len(hs))
	}
	h := hs[0]
	if !h.Decoding {
		t.Fatalf("the control channel is not decoding: %+v", h)
	}
	if !h.HasCarrier || math.Abs(h.CarrierOffsetHz-offHz) > 100 {
		t.Errorf("carrier = %+.0f Hz (have %v), want %+.0f ± 100", h.CarrierOffsetHz, h.HasCarrier, offHz)
	}
	if !h.HasSymbolTiming {
		t.Fatalf("no symbol timing after %.0f s of decoding: %+v", float64(len(iq))/rateHz, h)
	}
	t.Logf("carrier %+.0f Hz (%+.2f ppm); symbol timing %+.2f ppm over %.1f s",
		h.CarrierOffsetHz, h.CarrierOffsetHz/centerHz*1e6, h.SymbolTimingPPM, h.SymbolTimingSpanS)
	if h.SymbolTimingSpanS < 3 || math.Abs(h.SymbolTimingPPM-clockPPM) > 1 {
		t.Errorf("symbol timing = %+.2f ppm over %.1f s, want %+.1f ± 1 over at least 3 s", h.SymbolTimingPPM, h.SymbolTimingSpanS, clockPPM)
	}
}

// TestChannelClockEndsItsStretchOnLostIQ: a chunk the SDR's driver dropped
// shortens the stream by no whole number of symbols, and the channel's
// timing loop comes back a fraction of a symbol away. A line fitted across
// that step reads a true 0 ppm as several ppm, so a change in the driver's
// drop count (and in the receiver's own count of timing breaks) must end
// the stretch being fitted; a step nobody counted has to show in the
// reading's error estimate.
func TestChannelClockEndsItsStretchOnLostIQ(t *testing.T) {
	const (
		rateHz = 48_000.0
		sps    = 10.0
		block  = 400 // samples: 40 symbols
		blocks = 1200
		stepAt = blocks * 6 / 10
		step   = 3.0 // samples: 0.3 symbol
	)
	run := func(countDrop, countBreak bool) (r struct{ ppm, err float64 }) {
		var (
			n      int64
			pos    float64
			jit    float64
			breaks int
			lost   uint64
		)
		c := newChannelClock(rateHz, sps,
			func() (int64, float64, bool) { return n, pos + jit, true },
			func() int { return breaks },
			func(float64) bool { return true })
		rng := rand.New(rand.NewSource(1438))
		for i := 0; i < blocks; i++ {
			n += block / sps
			pos += block
			jit = rng.NormFloat64() * 0.03
			if i == stepAt {
				pos += step
				if countDrop {
					lost++
				}
				if countBreak {
					breaks++
				}
			}
			c.sample(lost)
		}
		got, ok := c.reading()
		if !ok {
			t.Fatal("no reading from 10 s")
		}
		r.ppm, r.err = got.PPM, got.ErrPPM
		return r
	}
	silent := run(false, false)
	t.Logf("a 0.3-symbol step nobody counted: %+.2f ± %.2f ppm", silent.ppm, silent.err)
	if math.Abs(silent.ppm) < 3 {
		t.Fatalf("the step biased the reading by only %.2f ppm: this test no longer shows the hazard", silent.ppm)
	}
	if math.Abs(silent.ppm) > silent.err {
		t.Errorf("an uncounted step read %+.2f ppm with an error estimate of %.2f: the estimate must cover it", silent.ppm, silent.err)
	}
	for name, got := range map[string]struct{ ppm, err float64 }{
		"the driver's drop count":     run(true, false),
		"the receiver's timing break": run(false, true),
	} {
		t.Logf("the same step, counted by %s: %+.2f ± %.2f ppm", name, got.ppm, got.err)
		if math.Abs(got.ppm) > 0.3 || got.err > 1 {
			t.Errorf("%s: read %+.2f ± %.2f ppm, want 0 within 0.3 and an estimate under 1", name, got.ppm, got.err)
		}
	}
}
