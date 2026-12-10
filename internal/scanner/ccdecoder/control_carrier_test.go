package ccdecoder

import (
	"io"
	"log/slog"
	"math"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// pumpP25ControlChannel runs signal through a real Decoder set on a P25
// Phase 1 control channel, mirroring the Run loop's lock bookkeeping, and
// returns the decoder for inspection.
func pumpP25ControlChannel(t *testing.T, signal []complex64, rateHz float64, freqHz uint32) (*Decoder, bool) {
	t.Helper()
	return pumpP25ControlChannelMode(t, signal, rateHz, freqHz, "")
}

// pumpP25ControlChannelMode is pumpP25ControlChannel with the system's
// p25_demod_mode set ("" = the default, C4FM).
func pumpP25ControlChannelMode(t *testing.T, signal []complex64, rateHz float64, freqHz uint32, demodMode string) (*Decoder, bool) {
	t.Helper()
	return pumpP25ControlChannelWith(t, signal, rateHz, freqHz, demodMode, nil, nil)
}

// pumpP25ControlChannelWith is pumpP25ControlChannelMode with the decoder's
// options open to the caller (mutate) and a hook run before each chunk is
// pumped (eachChunk, given the chunk's offset in signal).
func pumpP25ControlChannelWith(t *testing.T, signal []complex64, rateHz float64, freqHz uint32, demodMode string,
	mutate func(*Options), eachChunk func(d *Decoder, off int)) (*Decoder, bool) {
	t.Helper()
	bus := events.NewBus(1024)
	t.Cleanup(bus.Close)
	opts := Options{
		Bus: bus, IQ: &fakeIQSource{},
		Systems: []trunking.System{{
			Name: "Site", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{freqHz},
			P25Phase1DemodMode: demodMode,
		}},
		SampleRateHz: rateHz,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mutate != nil {
		mutate(&opts)
	}
	d, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	sub := bus.Subscribe()
	t.Cleanup(sub.Close)
	d.handleProgress(trunking.HuntProgress{System: "Site", AttemptedFreqHz: freqHz})
	if d.active == nil {
		t.Fatal("handleProgress did not install a pipeline")
	}
	if _, ok := d.ControlCarrier(); ok {
		t.Fatal("ControlCarrier reported a carrier before the control channel locked")
	}
	locked := false
	const chunk = 8192
	for off := 0; off < len(signal); off += chunk {
		if eachChunk != nil {
			eachChunk(d, off)
		}
		d.pump(signal[off:min(off+chunk, len(signal))])
		for drained := false; !drained; {
			select {
			case ev := <-sub.C:
				if ev.Kind == events.KindCCLocked {
					d.locked.Store(true)
					locked = true
				}
			default:
				drained = true
			}
		}
	}
	return d, locked
}

// TestControlCarrierSeesAnSDRClockError is the issue #1438 field case on
// the one signal an SDR receives all day. An SDR whose reference runs slow
// puts the control channel's carrier high and its symbols fast by the same
// ppm; the decoder must report both, so that a clock error can be told
// from a control channel typed off its frequency (carrier off, symbol rate
// on the nominal one) before a single call has been granted.
func TestControlCarrierSeesAnSDRClockError(t *testing.T) {
	const (
		nac    = 0x293
		freqHz = 154_250_000
		rateHz = 48_000.0
		// +4 ppm of 154.25 MHz is +617 Hz.
		clockPPM = 4.0
		offHz    = clockPPM * 154.25
	)
	clean := demod.ModulateP25C4FM(buildP25CCDibits(nac, 260), rateHz, 1800) // about 11 s

	for _, c := range []struct {
		name     string
		ratePPM  float64
		wantSym  float64
		wantSame bool
	}{
		{"the SDR's clock: carrier and symbol rate move together", clockPPM, clockPPM, true},
		{"a wrong frequency: the symbol rate stays put", 0, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			signal := clean
			if c.ratePPM != 0 {
				signal = demod.OffRate(clean, c.ratePPM)
			}
			signal = dsp.NewNCO(-offHz, rateHz).Mix(nil, signal)
			d, locked := pumpP25ControlChannel(t, signal, rateHz, freqHz)
			if !locked {
				t.Fatal("control channel never locked")
			}
			cc, ok := d.ControlCarrier()
			if !ok {
				t.Fatal("ControlCarrier reports nothing on a locked control channel")
			}
			if cc.System != "Site" || cc.FrequencyHz != freqHz {
				t.Errorf("identity = %q @ %d, want Site @ %d", cc.System, cc.FrequencyHz, freqHz)
			}
			if math.Abs(cc.OffsetHz-offHz) > 100 {
				t.Errorf("OffsetHz = %+.0f, want %+.0f ± 100", cc.OffsetHz, offHz)
			}
			if !cc.HaveSymbolTiming {
				t.Fatalf("no symbol timing after %.1f s of lock", float64(len(signal))/rateHz)
			}
			t.Logf("carrier %+.0f Hz (%+.2f ppm); symbol timing %+.2f ppm over %.1f s",
				cc.OffsetHz, cc.OffsetHz/freqHz*1e6, cc.SymbolTimingPPM, cc.SymbolTimingSpanS)
			if cc.SymbolTimingSpanS < 3 {
				t.Errorf("SymbolTimingSpanS = %.1f, want at least 3", cc.SymbolTimingSpanS)
			}
			if math.Abs(cc.SymbolTimingPPM-c.wantSym) > 1 {
				t.Errorf("SymbolTimingPPM = %+.2f, want %+.1f ± 1", cc.SymbolTimingPPM, c.wantSym)
			}
			carrierPPM := cc.OffsetHz / freqHz * 1e6
			if same := math.Abs(cc.SymbolTimingPPM-carrierPPM) < 1.5; same != c.wantSame {
				t.Errorf("carrier %+.2f ppm against symbol timing %+.2f ppm: agree=%v, want %v", carrierPPM, cc.SymbolTimingPPM, same, c.wantSame)
			}
		})
	}
}

// TestControlCarrierSymbolTimingSurvivesLostIQ: chunks lost on the way to
// the control decoder (shed at its decode queue, or dropped by the SDR's
// driver) shorten the stream by no whole number of symbols, and the timing
// loop comes back with its sampling instants a fraction of a symbol away. A
// line fitted across that step is wrong by 1.5 x step / length: 0.3 symbol
// lost from the middle of nine seconds reads about 10 ppm off, which would
// call a good SDR bad or a bad one good. The Phase 1 control channel has no
// framer that notices. A larger step stops the TSBKs for longer than the
// 0.4 s that ends a stretch anyway, but this one (0.3 symbol early) does
// not, so the loss counters have to end the stretch; a loss nobody counted
// has to show in the reading's own error estimate.
func TestControlCarrierSymbolTimingSurvivesLostIQ(t *testing.T) {
	const (
		freqHz   = 154_250_000
		rateHz   = 48_000.0
		clockPPM = 4.0
		holeAt   = 11 * 48_000 // well into the lock
		holeLen  = 4107        // 410.7 symbols
	)
	clean := demod.OffRate(demod.ModulateP25C4FM(buildP25CCDibits(0x293, 400), rateHz, 1800), clockPPM)
	if len(clean) < holeAt+holeLen+3*48_000 {
		t.Fatalf("fixture is %.1f s, too short for a hole at %.1f s", float64(len(clean))/rateHz, float64(holeAt)/rateHz)
	}
	signal := append(append([]complex64{}, clean[:holeAt]...), clean[holeAt+holeLen:]...)

	read := func(mutate func(*Options), eachChunk func(*Decoder, int)) ControlCarrier {
		t.Helper()
		d, locked := pumpP25ControlChannelWith(t, signal, rateHz, freqHz, "", mutate, eachChunk)
		if !locked {
			t.Fatal("control channel never locked")
		}
		cc, ok := d.ControlCarrier()
		if !ok || !cc.HaveSymbolTiming {
			t.Fatalf("no symbol timing on the locked control channel: %+v ok=%v", cc, ok)
		}
		return cc
	}
	// atHole runs fn once, on the first chunk that reaches the hole.
	atHole := func(fn func(*Decoder)) func(*Decoder, int) {
		done := false
		return func(d *Decoder, off int) {
			if !done && off+8192 > holeAt {
				done = true
				fn(d)
			}
		}
	}

	silent := read(nil, nil)
	t.Logf("a loss nobody counted: %+.2f ± %.2f ppm over %.1f s", silent.SymbolTimingPPM, silent.SymbolTimingErrPPM, silent.SymbolTimingSpanS)
	if math.Abs(silent.SymbolTimingPPM-clockPPM) < 3 {
		t.Fatalf("the hole moved the reading by only %.2f ppm: this test no longer shows the hazard", silent.SymbolTimingPPM-clockPPM)
	}
	if math.Abs(silent.SymbolTimingPPM-clockPPM) > silent.SymbolTimingErrPPM {
		t.Errorf("an uncounted loss read %+.2f ppm (true %+.1f) with an error estimate of %.2f: the estimate must cover it",
			silent.SymbolTimingPPM, clockPPM, silent.SymbolTimingErrPPM)
	}

	var driverDrops uint64
	for name, cc := range map[string]ControlCarrier{
		"the SDR driver's drop count": read(
			func(o *Options) { o.UpstreamIQLoss = func() uint64 { return driverDrops } },
			atHole(func(*Decoder) { driverDrops++ })),
		"the decode queue's drop count": read(nil, atHole(func(d *Decoder) { d.decodeDrops.Add(1) })),
	} {
		t.Logf("the same loss, counted by %s: %+.2f ± %.2f ppm over %.1f s", name, cc.SymbolTimingPPM, cc.SymbolTimingErrPPM, cc.SymbolTimingSpanS)
		if math.Abs(cc.SymbolTimingPPM-clockPPM) > 1 || cc.SymbolTimingErrPPM > 1.5 {
			t.Errorf("%s: read %+.2f ± %.2f ppm, want %+.1f within 1 and an estimate under 1.5", name, cc.SymbolTimingPPM, cc.SymbolTimingErrPPM, clockPPM)
		}
	}
}

// TestControlCarrierOnTheCQPSKDemodulator: with p25_demod_mode cqpsk the
// carrier is tracked by the CQPSK loop, not the C4FM AFC (which reads 0
// there), so the control channel's offset must come from that loop; a lock
// line built from the AFC alone read 0 Hz whatever the carrier did. The
// CQPSK path reports no symbol timing: its equalizer takes up timing drift
// before the loop sees it, so a reading there would be 0 on any SDR.
func TestControlCarrierOnTheCQPSKDemodulator(t *testing.T) {
	const (
		freqHz = 154_250_000
		rateHz = 48_000.0
		offHz  = 300.0
	)
	// An LSM (linear simulcast) transmitter: pi/4 DQPSK, with the dibits
	// through the inverse of the receiver's 2<->3 remap (its own inverse).
	dibits := buildP25CCDibits(0x293, 200)
	remap := [4]uint8{0, 1, 3, 2}
	for i, d := range dibits {
		dibits[i] = remap[d&3]
	}
	signal := demod.ModulatePiOver4DQPSK(dibits, 10, 8, 0.2, math.Pi/4)
	signal = demod.OffRate(signal, 4)
	signal = dsp.NewNCO(-offHz, rateHz).Mix(nil, signal)
	d, locked := pumpP25ControlChannelMode(t, signal, rateHz, freqHz, "cqpsk")
	if !locked {
		t.Fatal("control channel never locked on the CQPSK demodulator")
	}
	cc, ok := d.ControlCarrier()
	if !ok {
		t.Fatal("ControlCarrier reports nothing on a locked control channel")
	}
	t.Logf("carrier %+.0f Hz; symbol timing reported: %v", cc.OffsetHz, cc.HaveSymbolTiming)
	if math.Abs(cc.OffsetHz-offHz) > 100 {
		t.Errorf("OffsetHz = %+.0f, want %+.0f ± 100", cc.OffsetHz, offHz)
	}
	if cc.HaveSymbolTiming {
		t.Errorf("symbol timing %+.2f ppm reported on the CQPSK path, which cannot measure it", cc.SymbolTimingPPM)
	}
}

// TestControlCarrierForgetsALostLock: a reading from before the lock was
// lost says nothing about the next lock (a hunt may land on another site).
func TestControlCarrierForgetsALostLock(t *testing.T) {
	const rateHz = 48_000.0
	signal := demod.ModulateP25C4FM(buildP25CCDibits(0x293, 200), rateHz, 1800)
	d, locked := pumpP25ControlChannel(t, signal, rateHz, 154_250_000)
	if !locked {
		t.Fatal("control channel never locked")
	}
	if cc, ok := d.ControlCarrier(); !ok || !cc.HaveSymbolTiming {
		t.Fatalf("want a symbol-timing reading on the locked channel, got %+v ok=%v", cc, ok)
	}
	d.locked.Store(false)
	d.pump(make([]complex64, 4096))
	if _, ok := d.ControlCarrier(); ok {
		t.Error("ControlCarrier still reports after the lock was lost")
	}
	d.locked.Store(true)
	if cc, ok := d.ControlCarrier(); !ok || cc.HaveSymbolTiming {
		t.Errorf("after a re-lock the old symbol timing is still reported: %+v ok=%v", cc, ok)
	}
}
