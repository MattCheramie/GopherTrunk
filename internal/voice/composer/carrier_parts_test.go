package composer

import (
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// sendChunks hands iq to the source in receiver-sized chunks.
func sendChunks(src *fakeSource, iq []complex64, chunk int) {
	for i := 0; i < len(iq); i += chunk {
		src.SendIQ(iq[i:min(i+chunk, len(iq))])
	}
}

// TestVoiceDiagnosticsSymbolTimingSeesTheSDRClock is the issue #1438 field
// case with its second witness. An SDR whose reference runs slow tunes low,
// so the carrier reads high (+3.4 kHz at 772 MHz is +4.4 ppm), and it
// samples slow, so the symbols arrive +4.4 ppm fast. A seven-second Phase 2
// call must put both in its record: the offset split into the coarse seed
// that took it out and the fine loop's remainder, and a symbol timing
// reading that agrees with the carrier's ppm. That agreement is what tells
// a clock error from a wrong frequency.
func TestVoiceDiagnosticsSymbolTimingSeesTheSDRClock(t *testing.T) {
	const (
		rateHz  = 48_000
		offHz   = 3400
		clockPP = 4.4
	)
	// 20 superframes of voice on the granted logical channel: 7.2 s.
	dibits, _ := buildP25P2AirVoiceStream(20, [2]int{0, -1})
	iq := keyUpIQ(demod.OffRate(demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20), clockPP), rateHz, 300, offHz, 25)
	geom := sdr.TapGeometry{PhysicalSerial: "AIRSPY-1", PhysicalCenterHz: 771_850_000,
		TargetHz: 771_956_250, OffsetHz: 106_250, InRateHz: 6_000_000, OutRateHz: rateHz}
	src := geomSource{fakeSource: newFakeSource(), g: geom}
	src.chBuf = len(iq)/4096 + 2
	bus := events.NewBus(8)
	g := p25p2DiagGrant()
	eng := &endingEngine{bus: bus, grant: g}
	c, _, stop := diagComposer(t, src, eng, bus, 1500*time.Millisecond, rateHz)
	defer stop()

	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	sendChunks(src.fakeSource, iq, 4096)
	var rec VoiceDiagRecord
	waitFor(t, 30*time.Second, func() bool {
		var ok bool
		rec, ok = c.VoiceDiagnostic(77)
		return ok
	})
	if !rec.Outcome.VoiceSeen {
		t.Fatalf("no voice decoded: outcome %+v decode %v", rec.Outcome, rec.Decode)
	}
	sd := rec.SDR
	if sd.CarrierOffsetHz == nil || math.Abs(*sd.CarrierOffsetHz-offHz) > 100 {
		t.Fatalf("carrier_offset_hz = %v, want %d ± 100", sd.CarrierOffsetHz, offHz)
	}
	if sd.CarrierCoarseHz == nil || sd.CarrierAFCHz == nil {
		t.Fatalf("no coarse / afc split in %+v", sd)
	}
	if sum := *sd.CarrierCoarseHz + *sd.CarrierAFCHz; math.Abs(sum-*sd.CarrierOffsetHz) > 1.5 {
		t.Errorf("coarse %.0f + afc %.0f = %.0f, want the offset %.0f", *sd.CarrierCoarseHz, *sd.CarrierAFCHz, sum, *sd.CarrierOffsetHz)
	}
	// The coarse seed is what made this call decodable: the fine loop
	// reaches ±750 Hz.
	if math.Abs(*sd.CarrierCoarseHz-offHz) > 400 || math.Abs(*sd.CarrierAFCHz) > 400 {
		t.Errorf("coarse %.0f Hz / afc %.0f Hz: want the seed to hold most of %d Hz", *sd.CarrierCoarseHz, *sd.CarrierAFCHz, offHz)
	}
	if sd.SymbolTimingPPM == nil || sd.SymbolTimingSpanS == nil || sd.SymbolTimingErrPPM == nil {
		t.Fatalf("no symbol timing with its error estimate in %+v (decode %v)", sd, rec.Decode)
	}
	if *sd.SymbolTimingSpanS < 3 {
		t.Errorf("symbol_timing_span_s = %.1f, want at least 3", *sd.SymbolTimingSpanS)
	}
	t.Logf("carrier %+.0f Hz (%+.2f ppm) = coarse %+.0f + afc %+.0f; symbol timing %+.1f ± %.1f ppm over %.1f s",
		*sd.CarrierOffsetHz, *sd.CarrierOffsetPPM, *sd.CarrierCoarseHz, *sd.CarrierAFCHz, *sd.SymbolTimingPPM, *sd.SymbolTimingErrPPM, *sd.SymbolTimingSpanS)
	// Tight enough for the clock warning to judge a 4.4 ppm error by.
	if *sd.SymbolTimingErrPPM > clockSymTol(*sd.CarrierOffsetPPM) {
		t.Errorf("symbol_timing_err_ppm = %.2f on a clean Phase 2 call, want within the verdict's %.2f", *sd.SymbolTimingErrPPM, clockSymTol(*sd.CarrierOffsetPPM))
	}
	if math.Abs(*sd.SymbolTimingPPM-clockPP) > 1 {
		t.Errorf("symbol_timing_ppm = %+.1f over %.1f s, want %+.1f ± 1", *sd.SymbolTimingPPM, *sd.SymbolTimingSpanS, clockPP)
	}
	if sd.CarrierOffsetPPM == nil || judgeClockCause(*sd.CarrierOffsetPPM, *sd.SymbolTimingPPM) != clockCauseSDR {
		t.Errorf("carrier %v ppm against symbol timing %+.1f ppm does not read as the SDR's clock", sd.CarrierOffsetPPM, *sd.SymbolTimingPPM)
	}
}

// TestVoiceDiagnosticsSymbolTimingClearsTheSDR: the same carrier error with
// the symbol rate on the nominal one is a wrong frequency (a band plan, a
// transmitter), not this SDR's clock, and the record's two numbers say so.
func TestVoiceDiagnosticsSymbolTimingClearsTheSDR(t *testing.T) {
	const (
		rateHz = 48_000
		offHz  = 3400
	)
	dibits, _ := buildP25P2AirVoiceStream(20, [2]int{0, -1})
	iq := keyUpIQ(demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20), rateHz, 300, offHz, 25)
	src := newFakeSource()
	src.chBuf = len(iq)/4096 + 2
	bus := events.NewBus(8)
	g := p25p2DiagGrant()
	eng := &endingEngine{bus: bus, grant: g}
	c, _, stop := diagComposer(t, src, eng, bus, 1500*time.Millisecond, rateHz)
	defer stop()

	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	sendChunks(src, iq, 4096)
	var rec VoiceDiagRecord
	waitFor(t, 30*time.Second, func() bool {
		var ok bool
		rec, ok = c.VoiceDiagnostic(77)
		return ok
	})
	sd := rec.SDR
	if sd.SymbolTimingPPM == nil || sd.CarrierOffsetPPM == nil {
		t.Fatalf("record lacks symbol timing or carrier ppm: %+v (decode %v)", sd, rec.Decode)
	}
	t.Logf("carrier %+.2f ppm; symbol timing %+.1f ppm over %.1f s", *sd.CarrierOffsetPPM, *sd.SymbolTimingPPM, *sd.SymbolTimingSpanS)
	if math.Abs(*sd.SymbolTimingPPM) > 1 {
		t.Errorf("symbol_timing_ppm = %+.1f on an on-rate signal, want 0 ± 1", *sd.SymbolTimingPPM)
	}
	if got := judgeClockCause(*sd.CarrierOffsetPPM, *sd.SymbolTimingPPM); got != clockCauseFrequency {
		t.Errorf("carrier %+.2f ppm with symbol timing %+.1f ppm judged %v, want a frequency error", *sd.CarrierOffsetPPM, *sd.SymbolTimingPPM, got)
	}
}

// TestVoiceDiagnosticsShortCallHasNoSymbolTiming: three seconds on a
// carrier measure the symbol rate to several ppm at best, so a short call
// reports none rather than a number that looks like a measurement.
func TestVoiceDiagnosticsShortCallHasNoSymbolTiming(t *testing.T) {
	const rateHz = 48_000
	dibits, _ := buildP25P2AirVoiceStream(8, [2]int{0, -1}) // 2.9 s
	iq := keyUpIQ(demod.OffRate(demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20), 30), rateHz, 300, 500, 25)
	src := newFakeSource()
	src.chBuf = len(iq)/4096 + 2
	bus := events.NewBus(8)
	g := p25p2DiagGrant()
	eng := &endingEngine{bus: bus, grant: g}
	c, _, stop := diagComposer(t, src, eng, bus, 1500*time.Millisecond, rateHz)
	defer stop()
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	sendChunks(src, iq, 4096)
	var rec VoiceDiagRecord
	waitFor(t, 30*time.Second, func() bool {
		var ok bool
		rec, ok = c.VoiceDiagnostic(77)
		return ok
	})
	if rec.SDR.CarrierOffsetHz == nil {
		t.Fatalf("no carrier offset: %+v", rec.SDR)
	}
	if rec.SDR.SymbolTimingPPM != nil {
		t.Errorf("a 2.9 s call reported symbol_timing_ppm %+.1f over %.1f s", *rec.SDR.SymbolTimingPPM, *rec.SDR.SymbolTimingSpanS)
	}
}

// TestVoiceDiagnosticsDMRReportsCarrierOffset: a DMR call's record carries
// the carrier offset its receiver removed (issue #1438 named the DMR chain
// as one that measured the carrier and said nothing): the coarse acquirer's
// frozen correction plus the post-clock AFC, with the split. Before this the
// record of every DMR call read carrier_offset_hz=none.
func TestVoiceDiagnosticsDMRReportsCarrierOffset(t *testing.T) {
	const (
		sampleRate = 48_000.0
		deviation  = 1944.0
	)
	for _, offHz := range []float64{1500, -700} {
		dibits, _ := buildVoiceStream(t, 12)
		iq := keyUpIQ(demod.ModulateC4FM(dibits, 10, 8, 0.20, sampleRate, deviation), sampleRate, 200, offHz, 30)
		src := newFakeSource()
		src.chBuf = len(iq)/4096 + 2
		bus := events.NewBus(8)
		g := trunking.Grant{System: "DMRSite", Protocol: "dmr-tier3", CallID: 77, GroupID: 7, FrequencyHz: 460_000_000}
		eng := &endingEngine{bus: bus, grant: g}
		c, _, stop := diagComposer(t, src, eng, bus, 1500*time.Millisecond, uint32(sampleRate))

		bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
			Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
		waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
		sendChunks(src, iq, 4096)
		var rec VoiceDiagRecord
		waitFor(t, 30*time.Second, func() bool {
			var ok bool
			rec, ok = c.VoiceDiagnostic(77)
			return ok
		})
		stop()
		if !rec.Outcome.VoiceSeen {
			t.Fatalf("%+.0f Hz: no voice decoded: %+v / %v", offHz, rec.Outcome, rec.Decode)
		}
		sd := rec.SDR
		// The fixture's voice payloads are not random, and the post-clock
		// AFC follows the data's mean, so the reading is allowed 250 Hz.
		if sd.CarrierOffsetHz == nil || math.Abs(*sd.CarrierOffsetHz-offHz) > 250 {
			t.Fatalf("%+.0f Hz: carrier_offset_hz = %v, want within 250", offHz, optFloat(sd.CarrierOffsetHz))
		}
		if sd.CarrierCoarseHz == nil || sd.CarrierAFCHz == nil {
			t.Fatalf("%+.0f Hz: no coarse / afc split in %+v", offHz, sd)
		}
		t.Logf("%+.0f Hz: carrier %+.0f Hz = coarse %+.0f + afc %+.0f", offHz, *sd.CarrierOffsetHz, *sd.CarrierCoarseHz, *sd.CarrierAFCHz)
		if sum := *sd.CarrierCoarseHz + *sd.CarrierAFCHz; math.Abs(sum-*sd.CarrierOffsetHz) > 1.5 {
			t.Errorf("%+.0f Hz: coarse %.0f + afc %.0f != offset %.0f", offHz, *sd.CarrierCoarseHz, *sd.CarrierAFCHz, *sd.CarrierOffsetHz)
		}
		if ppm := *sd.CarrierOffsetHz / 460e6 * 1e6; sd.CarrierOffsetPPM == nil || math.Abs(*sd.CarrierOffsetPPM-ppm) > 0.01 {
			t.Errorf("%+.0f Hz: carrier_offset_ppm = %v, want %.2f", offHz, optFloat(sd.CarrierOffsetPPM), ppm)
		}
	}
}

func optFloat(p *float64) any {
	if p == nil {
		return "none"
	}
	return *p
}

// TestTETRADemuxPublishesCarrierOnlyOnSpeech: the shared TETRA receiver's
// AFC estimate is ambiguous by a quarter of the symbol rate, and speech
// does not decode in the wrong bucket, so a call takes the carrier offset
// only when its own CRC-valid speech count has moved.
func TestTETRADemuxPublishesCarrierOnlyOnSpeech(t *testing.T) {
	talking := &tetraSlotOwner{bt: &boundaryTracker{reading: &carrierReading{}}}
	silent := &tetraSlotOwner{bt: &boundaryTracker{reading: &carrierReading{}}}
	d := &tetraSlotDemux{owners: map[uint8]*tetraSlotOwner{4: talking}, wildcards: []*tetraSlotOwner{silent}}

	d.noteCarrier(4500) // nobody has decoded anything: a wrong-bucket estimate
	if _, ok := talking.bt.reading.load(); ok {
		t.Fatal("a call with no decoded speech took a carrier offset")
	}
	talking.speech.Add(2)
	d.noteCarrier(-310)
	if hz, ok := talking.bt.reading.load(); !ok || hz != -310 {
		t.Fatalf("talking call's offset = %v, %v; want -310", hz, ok)
	}
	if _, ok := silent.bt.reading.load(); ok {
		t.Error("the call that decoded nothing took the other call's evidence")
	}
	d.noteCarrier(4190) // no new speech since: the estimate is not vouched for
	if hz, _ := talking.bt.reading.load(); hz != -310 {
		t.Errorf("offset moved to %v with no new speech", hz)
	}
}

// TestTrackSmootherSteadiesAJitteryLoop: a loop reading that moves ±150 Hz
// around its mean is published within a few tens of Hz of it, and a move of
// the coarse stage underneath starts the mean over.
func TestTrackSmootherSteadiesAJitteryLoop(t *testing.T) {
	var s trackSmoother
	var last float64
	for i := 0; i < 200; i++ {
		jitter := 150.0
		if i%2 == 1 {
			jitter = -150
		}
		last = s.add(1200, 80+jitter)
	}
	if math.Abs(last-80) > 20 {
		t.Errorf("smoothed reading %.1f, want 80 ± 20", last)
	}
	if got := s.add(1800, -40); got != -40 {
		t.Errorf("after the coarse stage moved the mean read %.1f, want the new reading -40", got)
	}
}

// TestClockCauseJudgement pins what the symbol timing is taken to say.
func TestClockCauseJudgement(t *testing.T) {
	cases := []struct {
		carrier, sym float64
		want         clockCause
	}{
		{4.4, 4.4, clockCauseSDR},       // the field case
		{4.4, 3.2, clockCauseSDR},       // within 1.5 ppm
		{4.4, 0.2, clockCauseFrequency}, // carrier off, symbols on rate
		{-30, -27, clockCauseSDR},       // within 35 %
		{-30, 1, clockCauseFrequency},
		{-30, -15, clockCauseUnknown},  // neither
		{4.4, -4.4, clockCauseUnknown}, // opposite sign is not agreement
		{40, 0, clockCauseFrequency},
		// Too small a carrier error to tell the two readings apart.
		{2.0, 0.3, clockCauseUnknown},
		{1.4, 1.4, clockCauseUnknown},
		{3.0, 3.0, clockCauseUnknown},
	}
	for _, c := range cases {
		if got := judgeClockCause(c.carrier, c.sym); got != c.want {
			t.Errorf("carrier %+.1f ppm, symbol timing %+.1f ppm: judged %v, want %v", c.carrier, c.sym, got, c.want)
		}
	}
}

// TestClockWarningNamesTheCauseFromSymbolTiming: three trunked calls 4.4 ppm
// off whose symbol rate is off by the same amount warn about the SDR's
// clock and say the symbol rate agrees; the same carriers with the symbol
// rate on the nominal one must NOT send the operator to sdr.ppm.
func TestClockWarningNamesTheCauseFromSymbolTiming(t *testing.T) {
	run := func(symPPM, symErrPPM float64) string {
		bus := events.NewBus(8)
		c, logs, stop := diagComposer(t, newFakeSource(), &fakeEngine{}, bus, time.Second, 48_000, func(o *Options) {
			o.SDRDriver = func(string) string { return "rtlsdr" }
		})
		defer stop()
		for i, f := range []uint32{771_956_250, 772_206_250, 771_456_250} {
			hz := 4.4e-6 * float64(f)
			c.noteCallClock(callCarrier{freqHz: f, sdrSerial: "RTL-1"},
				carrierValues{hz: hz + float64(i)*20, have: true, symPPM: symPPM, symSpanS: 5, symErrPPM: symErrPPM, haveSym: true}, true)
		}
		return logs.String()
	}
	sdrLog := run(4.3, 0.4)
	if !strings.Contains(sdrLog, "this SDR's clock looks off") || !strings.Contains(sdrLog, "symbol rate is off by the same ppm") {
		t.Errorf("agreeing symbol timing: want the clock warning naming the agreement, got:\n%s", sdrLog)
	}
	if !strings.Contains(sdrLog, "symbol_timing_ppm=4.3") || !strings.Contains(sdrLog, "set this SDR's ppm") {
		t.Errorf("agreeing symbol timing: want symbol_timing_ppm and the ppm remedy, got:\n%s", sdrLog)
	}
	freqLog := run(0.2, 0.4)
	if !strings.Contains(freqLog, "its clock does not look like the cause") {
		t.Errorf("on-rate symbol timing: want the frequency warning, got:\n%s", freqLog)
	}
	if strings.Contains(freqLog, "set this SDR's ppm") || strings.Contains(freqLog, "this SDR's clock looks off") {
		t.Errorf("on-rate symbol timing must not send the operator to sdr.ppm, got:\n%s", freqLog)
	}

	// The same on-rate readings from a timing loop that was wandering (a
	// weak C4FM call: the reading's own error estimate is 4 ppm, as wide as
	// the carrier error it would have to judge) clear nobody. The calls'
	// carriers still agree, so the SDR is warned about, without a cause.
	looseLog := run(0.2, 4.0)
	if strings.Contains(looseLog, "its clock does not look like the cause") || strings.Contains(looseLog, "symbol_timing_ppm") {
		t.Errorf("symbol timing known to 4 ppm was used to judge a 4.4 ppm carrier error:\n%s", looseLog)
	}
	if !strings.Contains(looseLog, "this SDR's clock looks off") || strings.Contains(looseLog, "symbol rate is off by the same ppm") {
		t.Errorf("loose symbol timing: want the plain clock warning, got:\n%s", looseLog)
	}
}

// TestClockWarningNamesACauseOnceItIsKnown: the first warning often comes
// from calls too short for a symbol timing reading, and its remedy is a ppm
// correction. When later calls show the symbol rate on the nominal one,
// that remedy was the wrong one and the operator has to hear it: one more
// warning, naming the cause. After that the SDR is quiet, also when
// another source reads the other cause (calls and a control channel that
// disagreed would otherwise take turns for six hours).
func TestClockWarningNamesACauseOnceItIsKnown(t *testing.T) {
	bus := events.NewBus(8)
	c, logs, stop := diagComposer(t, newFakeSource(), &fakeEngine{}, bus, time.Second, 48_000, func(o *Options) {
		o.SDRDriver = func(string) string { return "rtlsdr" }
	})
	defer stop()
	warned := func() int { return strings.Count(logs.String(), "level=WARN") }
	freqs := []uint32{771_956_250, 772_206_250, 771_456_250}
	call := func(i int, m carrierValues) {
		f := freqs[i%len(freqs)]
		m.hz, m.have = 4.4e-6*float64(f), true
		c.noteCallClock(callCarrier{freqHz: f, sdrSerial: "RTL-1"}, m, true)
	}
	for i := 0; i < 3; i++ {
		call(i, carrierValues{}) // short calls: a carrier, no symbol timing
	}
	if warned() != 1 || !strings.Contains(logs.String(), "set this SDR's ppm") {
		t.Fatalf("three agreeing calls: want one clock warning with the ppm remedy, got:\n%s", logs.String())
	}
	call(3, carrierValues{})
	if warned() != 1 {
		t.Fatalf("an unchanged error with nothing new to say warned again:\n%s", logs.String())
	}
	onRate := carrierValues{symPPM: 0.2, symSpanS: 8, symErrPPM: 0.3, haveSym: true}
	call(4, onRate)
	if warned() != 1 {
		t.Fatalf("one call's symbol timing named a cause (want %d readings):\n%s", clockSymMinCalls, logs.String())
	}
	call(5, onRate)
	if warned() != 2 || !strings.Contains(logs.String(), "its clock does not look like the cause") {
		t.Fatalf("symbol timing on the nominal rate after a ppm warning: want one more warning naming the frequencies, got:\n%s", logs.String())
	}
	call(6, onRate)
	if warned() != 2 {
		t.Errorf("the named cause was repeated:\n%s", logs.String())
	}
	// The control channel on the same SDR reads the other cause. It is not
	// said: one named cause per error is enough to send the operator to
	// the record, and two that alternate help nobody.
	c.NoteControlCarrier("RTL-1", 770_106_250, 4.4e-6*770_106_250, &ControlSymbolTiming{PPM: 4.4, SpanSeconds: 30, ErrPPM: 0.3})
	if warned() != 2 {
		t.Errorf("a contradicting cause from the control channel warned again:\n%s", logs.String())
	}
}

// TestControlChannelSettlesTheClock: an SDR that hosts only a control
// channel, or one too far off for its voice chains to measure a carrier,
// has no calls to judge. Its control channel is locked all day: a carrier
// 3.4 kHz off whose symbol rate is off by the same ppm is the SDR's clock,
// said once; the carrier alone, a short symbol-timing stretch, or a small
// offset says nothing, and neither does a reading whose own error estimate
// is as wide as the question.
func TestControlChannelSettlesTheClock(t *testing.T) {
	bus := events.NewBus(8)
	c, logs, stop := diagComposer(t, newFakeSource(), &fakeEngine{}, bus, time.Second, 48_000, func(o *Options) {
		o.SDRDriver = func(string) string { return "airspy" }
		o.SDRPPM = func(string) (int, bool) { return 0, true }
	})
	defer stop()
	const cc = 770_106_250
	warned := func() int { return strings.Count(logs.String(), "level=WARN") }

	sym := func(ppm, spanS, errPPM float64) *ControlSymbolTiming {
		return &ControlSymbolTiming{PPM: ppm, SpanSeconds: spanS, ErrPPM: errPPM}
	}
	c.NoteControlCarrier("AIRSPY-1", cc, 3400, nil)               // no symbol timing
	c.NoteControlCarrier("AIRSPY-1", cc, 3400, sym(4.4, 6, 0.3))  // stretch too short
	c.NoteControlCarrier("AIRSPY-1", cc, 300, sym(0.4, 60, 0.2))  // on frequency
	c.NoteControlCarrier("AIRSPY-1", cc, 3400, sym(4.4, 30, 3.0)) // a loop that is wandering
	if n := warned(); n != 0 {
		t.Fatalf("%d warnings before the evidence was in:\n%s", n, logs.String())
	}
	c.NoteControlCarrier("AIRSPY-1", cc, 3400, sym(4.4, 30, 0.3))
	out := logs.String()
	if warned() != 1 || !strings.Contains(out, "this SDR's clock looks off") || !strings.Contains(out, `source="control channel"`) {
		t.Fatalf("want one clock warning from the control channel, got:\n%s", out)
	}
	for _, want := range []string{"sdr=AIRSPY-1", "carrier_offset_hz=3400", "symbol_timing_ppm=4.4", "ppm_configured=0", "airspy_calibrate"} {
		if !strings.Contains(out, want) {
			t.Errorf("warning lacks %q:\n%s", want, out)
		}
	}
	// Said once: the next readings of the same error are quiet.
	c.NoteControlCarrier("AIRSPY-1", cc, 3420, sym(4.5, 30, 0.3))
	if n := warned(); n != 1 {
		t.Errorf("%d warnings for one unchanged error, want 1", n)
	}

	// A control channel typed 3.4 kHz off its channel on a good SDR: the
	// symbol rate is on the nominal one, and the warning says frequency.
	c.NoteControlCarrier("RTL-2", cc, 3400, sym(0.1, 30, 0.3))
	if out := logs.String(); !strings.Contains(out, "its clock does not look like the cause") || !strings.Contains(out, "sdr=RTL-2") {
		t.Errorf("want the frequency warning for RTL-2, got:\n%s", out)
	}
}

// steppedClock is a timing loop on a stream at exactly the nominal symbol
// rate that loses a non-integer number of symbols partway: the loop comes
// back with its sampling instants shifted by a fraction of a symbol.
type steppedClock struct {
	n   int64
	pos float64
}

func (c *steppedClock) SymbolClock() (int64, float64, bool) { return c.n, c.pos, true }
func (c *steppedClock) SamplesPerSymbol() float64           { return 8 }

// TestSymbolTimingEndsItsStretchAtADiscontinuity: samples lost upstream put
// a step in the line the symbol timing is fitted through, and a line across
// a step of 0.4 symbol in ten seconds reads a true 0 ppm as about 10. Each
// way the chain learns of a discontinuity (its stream's IQ loss count, its
// framer's count of broken frames, a timing seed) must end the stretch, so
// the reading comes from one side of the step; a step nobody reported has
// to show in the reading's error estimate.
func TestSymbolTimingEndsItsStretchAtADiscontinuity(t *testing.T) {
	const (
		rateHz = 48_000.0
		block  = 400 // samples: 50 symbols
		blocks = 1200
		stepAt = blocks * 6 / 10
		step   = 3.2 // samples: 0.4 symbol
	)
	run := func(report func(s *symbolTiming, lost *uint64, frameBreaks *int)) carrierValues {
		var lost uint64
		bt := &boundaryTracker{reading: &carrierReading{}, iqLost: func() uint64 { return lost }}
		clock := &steppedClock{}
		s := newSymbolTiming(bt, clock, rateHz)
		frameBreaks := 0
		// A loop's sampling instant moves a little from block to block.
		rng := rand.New(rand.NewSource(1438))
		for i := 0; i < blocks; i++ {
			clock.n += block / 8
			clock.pos += block
			jitter := rng.NormFloat64() * 0.03
			if i == stepAt {
				clock.pos += step
				if report != nil {
					report(s, &lost, &frameBreaks)
				}
			}
			saved := clock.pos
			clock.pos += jitter
			s.discontinuity(frameBreaks)
			s.observe(true)
			clock.pos = saved
		}
		return bt.reading.values()
	}

	unreported := run(nil)
	if !unreported.haveSym {
		t.Fatal("no reading from 10 s")
	}
	t.Logf("a 0.4-symbol step nobody reported: %+.2f ± %.2f ppm", unreported.symPPM, unreported.symErrPPM)
	if math.Abs(unreported.symPPM) < 3 {
		t.Fatalf("the step biased the reading by only %.2f ppm: this test no longer shows the hazard", unreported.symPPM)
	}
	if math.Abs(unreported.symPPM) > unreported.symErrPPM {
		t.Errorf("an unreported step read %+.2f ppm with an error estimate of %.2f: the estimate must cover it", unreported.symPPM, unreported.symErrPPM)
	}
	if (clockReading{symPPM: unreported.symPPM, symErrPPM: unreported.symErrPPM, haveSym: true}).symUsable(4.4) {
		t.Error("a reading across an unreported step would be used to judge a 4.4 ppm carrier error")
	}

	for name, report := range map[string]func(*symbolTiming, *uint64, *int){
		"the stream's IQ loss count": func(_ *symbolTiming, lost *uint64, _ *int) { *lost++ },
		"a timing seed":              func(s *symbolTiming, _ *uint64, _ *int) { s.reseeded() },
		"the framer's break count":   func(_ *symbolTiming, _ *uint64, frameBreaks *int) { *frameBreaks++ },
	} {
		got := run(report)
		if !got.haveSym {
			t.Errorf("%s: no reading", name)
			continue
		}
		t.Logf("the same step, reported by %s: %+.2f ± %.2f ppm over %.1f s", name, got.symPPM, got.symErrPPM, got.symSpanS)
		if math.Abs(got.symPPM) > 0.3 || got.symErrPPM > 1 {
			t.Errorf("%s: read %+.2f ± %.2f ppm, want 0 within 0.3 and an estimate under 1", name, got.symPPM, got.symErrPPM)
		}
	}
}

// TestVoiceDiagnosticsP25Phase1SymbolTiming: a Phase 1 (C4FM) call on an SDR
// whose sample clock is 4.4 ppm off puts the symbol timing in its record
// with the reading's own error estimate, and a hole in the call's IQ (48.3
// symbols lost at once, which no counter reported) does not bend it: the
// chain's LDU assembler sees the frame arrive short and the decoded frames
// pause, and either ends the stretch being fitted. A line across that hole
// would read about 10 ppm off.
func TestVoiceDiagnosticsP25Phase1SymbolTiming(t *testing.T) {
	const (
		rateHz  = 48_000
		clockPP = 4.4
		ldus    = 62 // 11.2 s
		// 10 samples per symbol; the stream opens with a 400-symbol lead-in.
		sps, lead, lduSyms = 10, 400, 864
	)
	dibits, _ := buildP25P1VoiceStream(t, ldus)
	clean := demod.OffRate(demod.ModulateP25C4FM(dibits, rateHz, 1800), clockPP)
	cut := (lead + 40*lduSyms + 500) * sps // 7.3 s in
	holed := append(append([]complex64{}, clean[:cut]...), clean[cut+483:]...)

	for name, iq := range map[string][]complex64{"an unbroken call": clean, "a call with a hole in its IQ": holed} {
		t.Run(name, func(t *testing.T) {
			iq = append(append([]complex64{}, iq...), demod.ModulateP25C4FM(make([]uint8, 1200), rateHz, 1800)...)
			src := newFakeSource()
			src.chBuf = len(iq)/1024 + 2
			bus := events.NewBus(8)
			g := trunking.Grant{System: "P25P1Site", Protocol: "p25", CallID: 77, GroupID: 42, FrequencyHz: 851_000_000}
			eng := &endingEngine{bus: bus, grant: g}
			c, _, stop := diagComposer(t, src, eng, bus, 1500*time.Millisecond, rateHz)
			defer stop()
			bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
				Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
			waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
			sendChunks(src, iq, 1024)
			var rec VoiceDiagRecord
			waitFor(t, 30*time.Second, func() bool {
				var ok bool
				rec, ok = c.VoiceDiagnostic(77)
				return ok
			})
			if !rec.Outcome.VoiceSeen {
				t.Fatalf("no voice decoded: outcome %+v decode %v", rec.Outcome, rec.Decode)
			}
			sd := rec.SDR
			if sd.SymbolTimingPPM == nil || sd.SymbolTimingErrPPM == nil || sd.SymbolTimingSpanS == nil {
				t.Fatalf("no symbol timing with its error estimate in %+v (decode %v)", sd, rec.Decode)
			}
			off := math.Abs(*sd.SymbolTimingPPM - clockPP)
			t.Logf("symbol timing %+.2f ± %.2f ppm over %.1f s (true %+.1f)", *sd.SymbolTimingPPM, *sd.SymbolTimingErrPPM, *sd.SymbolTimingSpanS, clockPP)
			if off > 2 {
				t.Errorf("symbol_timing_ppm = %+.2f, want %+.1f within 2", *sd.SymbolTimingPPM, clockPP)
			}
			if off > *sd.SymbolTimingErrPPM {
				t.Errorf("symbol_timing_ppm is %.2f from the truth with symbol_timing_err_ppm %.2f: the estimate must cover it", off, *sd.SymbolTimingErrPPM)
			}
		})
	}
}
