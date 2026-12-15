package composer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	p25p2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Tests for the per-call voice diagnostic record (issue #1438).

// geomSource is a fake voice source that is a DDC tap, like
// wbvoice.VirtualTuner.
type geomSource struct {
	*fakeSource
	g sdr.TapGeometry
}

func (s geomSource) TapGeometry() sdr.TapGeometry { return s.g }

// endingEngine is a fakeEngine whose EndCall publishes the CallEnd the real
// engine would, so the composer finishes the call. refuse makes EndCall
// answer false, as the engine does for a call already ended another way.
type endingEngine struct {
	fakeEngine
	bus    *events.Bus
	grant  trunking.Grant
	refuse bool
}

func (e *endingEngine) EndCall(serial string, reason trunking.EndReason) bool {
	e.fakeEngine.EndCall(serial, reason)
	if e.refuse {
		return false
	}
	e.bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
		Grant: e.grant, DeviceSerial: serial, Reason: reason, EndedAt: time.Now(),
	}})
	return true
}

// diagComposer builds a running composer with voice diagnostics on and its
// log captured.
func diagComposer(t *testing.T, src IQSource, eng EngineHooks, bus *events.Bus, hangtime time.Duration, rateHz uint32, opts ...func(*Options)) (*Composer, *syncBuffer, func()) {
	t.Helper()
	logs := &syncBuffer{}
	o := Options{
		Bus:              bus,
		Devices:          &fakeDevices{src: map[string]IQSource{"VOICE-1": src}},
		Sink:             &recordingSink{},
		Engine:           eng,
		IQSampleRate:     rateHz,
		PCMSampleRate:    8000,
		TouchInterval:    30 * time.Millisecond,
		VoiceHangtime:    hangtime,
		VoiceDiagnostics: true,
		Log:              slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
	}
	for _, f := range opts {
		f(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go c.Run(ctx)
	return c, logs, func() {
		cancel()
		c.Close()
		bus.Close()
	}
}

func p25p2DiagGrant() trunking.Grant {
	return trunking.Grant{
		System: "P25P2Site", Protocol: "p25-phase2", CallID: 77,
		GroupID: 200, SourceID: 1234, FrequencyHz: 771_956_250,
		ChannelID: 2, ChannelNum: 0x1A3, Timeslot: 1, NAC: 0x164,
		P25Phase2Decode: trunking.P25Phase2Decode{Seed: p25p2TestSeed},
	}
}

// TestVoiceDiagnosticsRecordShowsWrongSlotCall is the reporter's case in one
// record: a Phase 2 grant for timeslot 1 whose carrier carries voice only on
// the other logical channel. The tap delivered every chunk (none dropped), so
// the record must show that, the level of what arrived, the DDC tap's
// geometry, the voice on logical channel 1 beside the grant's timeslot, and
// that no voice of this call was decoded.
func TestVoiceDiagnosticsRecordShowsWrongSlotCall(t *testing.T) {
	const rateHz = 48_000
	dibits, _ := buildP25P2AirVoiceStream(8, [2]int{-1, 900_000})
	iq := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	const chunk = 4096
	var chunks [][]complex64
	for i := 0; i < len(iq); i += chunk {
		chunks = append(chunks, iq[i:min(i+chunk, len(iq))])
	}
	var sumSq, peakSq float64
	for _, s := range iq {
		p := float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
		sumSq += p
		peakSq = math.Max(peakSq, p)
	}
	wantRMS := math.Round(10*math.Log10(sumSq/float64(len(iq))+1e-12)*10) / 10
	wantPeak := math.Round(10*math.Log10(peakSq+1e-12)*10) / 10

	geom := sdr.TapGeometry{PhysicalSerial: "AIRSPY-1", PhysicalCenterHz: 771_850_000,
		TargetHz: 771_956_250, OffsetHz: 106_250, InRateHz: 6_000_000, OutRateHz: 48_000}
	src := geomSource{fakeSource: newFakeSource(), g: geom}
	src.chBuf = len(chunks) + 1
	bus := events.NewBus(8)
	c, logs, stop := diagComposer(t, src, &fakeEngine{}, bus, 15*time.Second, rateHz)
	defer stop()

	g := p25p2DiagGrant()
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	for _, ch := range chunks {
		src.SendIQ(ch)
	}
	// Every chunk metered means every chunk reached the chain, which
	// decodes a chunk before it reads the next one or sees the end.
	waitFor(t, 20*time.Second, func() bool {
		d := c.callDiagFor("VOICE-1")
		if d == nil {
			return false
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.samples == uint64(len(iq))
	})
	bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
		Grant: g, DeviceSerial: "VOICE-1", Reason: trunking.EndReasonNormal, EndedAt: time.Now()}})

	var rec VoiceDiagRecord
	waitFor(t, 5*time.Second, func() bool {
		var ok bool
		rec, ok = c.VoiceDiagnostic(77)
		return ok
	})

	if rec.Grant.Timeslot != 1 || rec.Grant.FrequencyHz != g.FrequencyHz || rec.Grant.NAC != 0x164 ||
		rec.Grant.ChannelNum != 0x1A3 || rec.Talkgroup != 200 || rec.Protocol != "p25-phase2" {
		t.Errorf("grant half = %+v (tg %d, %s)", rec.Grant, rec.Talkgroup, rec.Protocol)
	}
	tap := rec.Tap
	if tap.Chunks != uint64(len(chunks)) || tap.Samples != uint64(len(iq)) {
		t.Errorf("tap counted %d chunks / %d samples, sent %d / %d", tap.Chunks, tap.Samples, len(chunks), len(iq))
	}
	if tap.DroppedChunks == nil || *tap.DroppedChunks != 0 {
		t.Errorf("dropped_chunks = %v, want 0", tap.DroppedChunks)
	}
	if tap.RMSDbFS == nil || *tap.RMSDbFS != wantRMS || tap.PeakDbFS == nil || *tap.PeakDbFS != wantPeak {
		t.Errorf("level rms %v peak %v, want %.1f / %.1f", tap.RMSDbFS, tap.PeakDbFS, wantRMS, wantPeak)
	}
	if tap.DDC == nil || *tap.DDC != geom {
		t.Errorf("ddc = %+v, want %+v", tap.DDC, geom)
	}
	if tap.FirstChunkMs == nil || tap.RateHz != rateHz {
		t.Errorf("first_chunk_ms %v rate %v", tap.FirstChunkMs, tap.RateHz)
	}
	if got := rec.Decode["voice_bursts_by_lch"]; got == nil || !strings.HasPrefix(got.(string), "0/") || got == "0/0" {
		t.Errorf("decode voice_bursts_by_lch = %v, want 0/N with N > 0", got)
	}
	if rec.Decode["grant_timeslot"] != uint8(1) || rec.Decode["voice_bursts"] != uint64(0) {
		t.Errorf("decode grant_timeslot %v voice_bursts %v", rec.Decode["grant_timeslot"], rec.Decode["voice_bursts"])
	}
	if _, has := rec.Decode["serial"]; has {
		t.Error("decode repeats the serial the record already holds")
	}
	if o := rec.Outcome; o.EndedBy != voiceDiagEndedByEngine || o.Reason != "normal" || o.VoiceSeen || o.FirstVoiceMs != nil {
		t.Errorf("outcome = %+v", o)
	}
	if _, err := json.Marshal(rec); err != nil {
		t.Fatalf("record does not marshal: %v", err)
	}

	out := logs.String()
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "composer: voice call diagnostics") {
			line = l
		}
	}
	for _, want := range []string{"call_id=77", "tap.chunks=", "tap.offset_hz=106250", "decode.voice_bursts_by_lch=0/",
		"decode.grant_timeslot=1", "outcome.ended_by=engine", "grant.timeslot=1"} {
		if !strings.Contains(line, want) {
			t.Errorf("diagnostics line is missing %q:\n%s", want, line)
		}
	}
}

// TestVoiceDiagnosticsNoVoiceWindow: a call whose tap delivers nothing is
// ended by the voice chain at the no-voice startup window, and both the
// record and a log line say so with the window (the reporter's 7 s timeouts).
func TestVoiceDiagnosticsNoVoiceWindow(t *testing.T) {
	bus := events.NewBus(8)
	g := trunking.Grant{System: "S", Protocol: "p25", CallID: 9, GroupID: 5, FrequencyHz: 851_000_000}
	eng := &endingEngine{bus: bus, grant: g}
	c, logs, stop := diagComposer(t, newFakeSource(), eng, bus, 100*time.Millisecond, 2_400_000)
	defer stop()
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})

	var rec VoiceDiagRecord
	waitFor(t, 10*time.Second, func() bool {
		var ok bool
		rec, ok = c.VoiceDiagnostic(9)
		return ok
	})
	o := rec.Outcome
	if o.EndedBy != voiceDiagEndedByNoVoice || o.Reason != "timeout" || o.VoiceSeen || o.NoVoiceWindowMs != 200 {
		t.Errorf("outcome = %+v, want ended_by no_voice_window, reason timeout, window 200 ms", o)
	}
	if o.DurationMs < 200 {
		t.Errorf("duration %d ms is shorter than the window", o.DurationMs)
	}
	if rec.Tap.Chunks != 0 || rec.Tap.FirstChunkMs != nil || rec.Tap.RMSDbFS != nil {
		t.Errorf("tap = %+v, want nothing delivered", rec.Tap)
	}
	// The P25 Phase 1 counters are there even though no LDU decoded, so
	// no quality line was logged.
	if rec.Decode["ldus"] != uint64(0) {
		t.Errorf("decode = %v, want ldus 0", rec.Decode)
	}
	// Nothing arrived, so no carrier was measured, and the composer was
	// given no ppm lookup.
	if rec.SDR.Serial != "VOICE-1" || rec.SDR.PPMConfigured != nil || rec.SDR.CarrierOffsetHz != nil ||
		rec.SDR.CarrierOffsetPPM != nil {
		t.Errorf("sdr = %+v, want serial VOICE-1 and nothing else", rec.SDR)
	}
	out := logs.String()
	if !strings.Contains(out, "composer: no voice decoded within the no-voice startup window") ||
		!strings.Contains(out, "window_ms=200") {
		t.Errorf("no no-voice-window line with the window:\n%s", out)
	}
	if !strings.Contains(out, `sdr=VOICE-1 carrier_offset="not measured"`) {
		t.Errorf("no-voice-window line does not say the carrier was not measured:\n%s", out)
	}
}

// TestVoiceDiagnosticsReportCarrierOffset is the issue #1438 field case in
// the record: a Phase 2 call through a wideband Airspy tap whose clock is
// +4.4 ppm off (+3.4 kHz at 772 MHz), keyed up 300 ms after the grant, with
// no voice on the granted slot, so the no-voice window ends it. The no-voice
// line and the record must name the physical SDR, its configured ppm, and the
// offset the receiver measured, in Hz and in ppm, so a ppm error shows up as
// a ppm error.
func TestVoiceDiagnosticsReportCarrierOffset(t *testing.T) {
	const (
		rateHz = 48_000
		offHz  = 3400
	)
	dibits, _ := buildP25P2AirVoiceStream(8, [2]int{-1, 900_000})
	iq := keyUpIQ(demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20), rateHz, 300, offHz, 20)
	const chunk = 4096
	var chunks [][]complex64
	for i := 0; i < len(iq); i += chunk {
		chunks = append(chunks, iq[i:min(i+chunk, len(iq))])
	}
	geom := sdr.TapGeometry{PhysicalSerial: "AIRSPY-1", PhysicalCenterHz: 771_850_000,
		TargetHz: 771_956_250, OffsetHz: 106_250, InRateHz: 6_000_000, OutRateHz: rateHz}
	src := geomSource{fakeSource: newFakeSource(), g: geom}
	src.chBuf = len(chunks) + 1
	bus := events.NewBus(8)
	g := p25p2DiagGrant()
	eng := &endingEngine{bus: bus, grant: g}
	var asked []string
	var askedMu sync.Mutex
	c, logs, stop := diagComposer(t, src, eng, bus, 1500*time.Millisecond, rateHz, func(o *Options) {
		o.SDRPPM = func(serial string) (int, bool) {
			askedMu.Lock()
			asked = append(asked, serial)
			askedMu.Unlock()
			return 0, serial == "AIRSPY-1"
		}
	})
	defer stop()

	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	for _, ch := range chunks {
		src.SendIQ(ch)
	}
	var rec VoiceDiagRecord
	waitFor(t, 20*time.Second, func() bool {
		var ok bool
		rec, ok = c.VoiceDiagnostic(77)
		return ok
	})

	askedMu.Lock()
	if len(asked) == 0 || asked[0] != "AIRSPY-1" {
		t.Errorf("ppm looked up for %v, want the tap's physical SDR AIRSPY-1", asked)
	}
	askedMu.Unlock()
	if rec.Outcome.EndedBy != voiceDiagEndedByNoVoice {
		t.Fatalf("outcome = %+v, want ended by the no-voice window", rec.Outcome)
	}
	sd := rec.SDR
	if sd.Serial != "AIRSPY-1" || sd.PPMConfigured == nil || *sd.PPMConfigured != 0 {
		t.Errorf("sdr = %+v, want AIRSPY-1 with ppm_configured 0", sd)
	}
	// The receiver's measurement of the offset, and the same in ppm of the
	// grant frequency.
	if sd.CarrierOffsetHz == nil || math.Abs(*sd.CarrierOffsetHz-offHz) > 100 {
		t.Fatalf("carrier_offset_hz = %v, want %d ± 100", sd.CarrierOffsetHz, offHz)
	}
	wantPPM := *sd.CarrierOffsetHz / float64(g.FrequencyHz) * 1e6
	if sd.CarrierOffsetPPM == nil || math.Abs(*sd.CarrierOffsetPPM-wantPPM) > 0.01 {
		t.Errorf("carrier_offset_ppm = %v, want %.2f", sd.CarrierOffsetPPM, wantPPM)
	}
	if rec.Decode["carrier_seed"] != "measured" {
		t.Errorf("decode carrier_seed = %v, want measured", rec.Decode["carrier_seed"])
	}

	hz := int(math.Round(*sd.CarrierOffsetHz))
	var noVoice, diagLine string
	for _, l := range strings.Split(logs.String(), "\n") {
		switch {
		case strings.Contains(l, "no voice decoded within the no-voice startup window"):
			noVoice = l
		case strings.Contains(l, "composer: voice call diagnostics"):
			diagLine = l
		}
	}
	for _, want := range []string{"sdr=AIRSPY-1", "ppm_configured=0",
		fmt.Sprintf("carrier_offset_hz=%d", hz), "carrier_offset_ppm=4."} {
		if !strings.Contains(noVoice, want) {
			t.Errorf("no-voice line is missing %q:\n%s", want, noVoice)
		}
	}
	for _, want := range []string{"sdr.serial=AIRSPY-1", "sdr.ppm_configured=0", "sdr.carrier_offset_hz=",
		"sdr.carrier_offset_ppm=4.", "decode.carrier_seed=measured"} {
		if !strings.Contains(diagLine, want) {
			t.Errorf("diagnostics line is missing %q:\n%s", want, diagLine)
		}
	}
}

// TestVoiceDiagnosticsOffBuildsNothing: with diagnostics off no record is
// kept, no line is logged, and the boundary tracker meters nothing.
func TestVoiceDiagnosticsOffBuildsNothing(t *testing.T) {
	src := newFakeSource()
	bus := events.NewBus(8)
	logs := &syncBuffer{}
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"VOICE-1": src}},
		Sink:          &recordingSink{},
		Engine:        &fakeEngine{},
		IQSampleRate:  2_400_000,
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
		Log:           slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	defer c.Close()
	defer bus.Close()

	publishStartFM(bus, "VOICE-1")
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	if d := c.callDiagFor("VOICE-1"); d != nil {
		t.Fatal("a record was opened with diagnostics off")
	}
	src.SendIQ(make([]complex64, 4800))
	publishEnd(bus, "VOICE-1")
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 0 })
	time.Sleep(50 * time.Millisecond)
	if n := len(c.RecentVoiceDiagnostics(0)); n != 0 {
		t.Errorf("%d records kept with diagnostics off", n)
	}
	if strings.Contains(logs.String(), "voice call diagnostics") {
		t.Error("diagnostics line logged with diagnostics off")
	}
	if c.VoiceDiagnosticsEnabled() {
		t.Error("reports enabled")
	}
	c.SetVoiceDiagnostics(true)
	if !c.VoiceDiagnosticsEnabled() {
		t.Error("SetVoiceDiagnostics(true) did not switch it on")
	}
}

// TestBoundaryTrackerEndedByFollowsTheEngine: the record credits the voice
// chain with ending the call only when the engine took that end; a call the
// control channel had already ended reads as ended by the engine.
func TestBoundaryTrackerEndedByFollowsTheEngine(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		bus := events.NewBus(8)
		eng := &endingEngine{bus: bus, refuse: refuse}
		c, err := New(Options{Bus: bus, Devices: &fakeDevices{}, Engine: eng, IQSampleRate: 48_000})
		if err != nil {
			t.Fatal(err)
		}
		d := newCallDiag(trunking.CallStart{DeviceSerial: "V"}, 48_000, time.Second, time.Now(), callCarrier{})
		c.diags["V"] = d
		bt := c.newBoundaryTracker("V", 0, nil)
		if bt.diag != d {
			t.Fatal("tracker did not find the call's record")
		}
		bt.end(trunking.EndReasonNormal, voiceDiagEndedByHangtime)
		rec := d.finish(trunking.CallEnd{Reason: trunking.EndReasonNormal}, nil, carrierValues{}, time.Now())
		want := voiceDiagEndedByHangtime
		if refuse {
			want = voiceDiagEndedByEngine
		}
		if rec.Outcome.EndedBy != want {
			t.Errorf("refuse=%v: ended_by %q, want %q", refuse, rec.Outcome.EndedBy, want)
		}
		if rec.Tap.DroppedChunks != nil {
			t.Error("dropped_chunks reported without a loss reader")
		}
		// Run never started, so Close would wait out its 1 s drain.
		c.sub.Close()
		bus.Close()
	}
}

// TestVoiceDiagStoreKeepsNewestFirst: the store returns records newest first,
// overwrites the oldest past voiceDiagKeep, and finds a kept call by id.
func TestVoiceDiagStoreKeepsNewestFirst(t *testing.T) {
	c := &Composer{}
	for i := 1; i <= voiceDiagKeep+10; i++ {
		c.voiceDiags.add(VoiceDiagRecord{CallID: uint64(i)})
	}
	got := c.RecentVoiceDiagnostics(0)
	if len(got) != voiceDiagKeep {
		t.Fatalf("kept %d, want %d", len(got), voiceDiagKeep)
	}
	if got[0].CallID != voiceDiagKeep+10 || got[len(got)-1].CallID != 11 {
		t.Errorf("order: first %d last %d", got[0].CallID, got[len(got)-1].CallID)
	}
	for i := 1; i < len(got); i++ {
		if got[i].CallID != got[i-1].CallID-1 {
			t.Fatalf("not newest first at %d: %d after %d", i, got[i].CallID, got[i-1].CallID)
		}
	}
	if top := c.RecentVoiceDiagnostics(3); len(top) != 3 || top[2].CallID != voiceDiagKeep+8 {
		t.Errorf("limit 3 = %v", top)
	}
	if _, ok := c.VoiceDiagnostic(10); ok {
		t.Error("an overwritten record is still found")
	}
	if r, ok := c.VoiceDiagnostic(11); !ok || r.CallID != 11 {
		t.Error("the oldest kept record is not found")
	}

	// Scan-list calls all carry call_id 0: 0 must not pick one of them.
	c.voiceDiags.add(VoiceDiagRecord{CallID: 0, Serial: "conv"})
	if _, ok := c.VoiceDiagnostic(0); ok {
		t.Error("call_id 0 resolved to a record")
	}

	var small Composer
	small.voiceDiags.add(VoiceDiagRecord{CallID: 1})
	small.voiceDiags.add(VoiceDiagRecord{CallID: 2})
	if g := small.RecentVoiceDiagnostics(0); len(g) != 2 || g[0].CallID != 2 {
		t.Errorf("before the ring wraps: %v", g)
	}
}

// TestP25P2CallCensusShowsVoiceOnTheOtherSlot: the census line itself (always
// on) carries the grant's timeslot and the voice bursts per logical channel,
// so a call whose voice rode the other channel reads as such without the
// diagnostic record. The reporter's census showed voice_bursts=0 and
// other_slot_voice_bursts=4 with no slot identity beside them.
func TestP25P2CallCensusShowsVoiceOnTheOtherSlot(t *testing.T) {
	logs := &syncBuffer{}
	c, err := New(Options{
		Bus: events.NewBus(8), Devices: &fakeDevices{}, Sink: &recordingSink{},
		Engine: &fakeEngine{}, IQSampleRate: 48_000, TouchInterval: 30 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	dibits, _ := buildP25P2AirVoiceStream(8, [2]int{-1, 900_000})
	iq := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	iqCh := make(chan []complex64, 1)
	iqCh <- iq
	close(iqCh)
	done := make(chan struct{})
	c.runP25Phase2VoiceChain(context.Background(), "VOICE-1", "S",
		p25p2.MACDecodeConfig{Seed: p25p2TestSeed}, 1, 0, iqCh, 48_000, done)
	<-done
	out := logs.String()
	if !strings.Contains(out, "grant_timeslot=1") {
		t.Errorf("census has no grant_timeslot=1:\n%s", out)
	}
	if !strings.Contains(out, "voice_bursts_by_lch=0/") || strings.Contains(out, "voice_bursts_by_lch=0/0 ") {
		t.Errorf("census does not show voice on logical channel 1 only:\n%s", out)
	}
	if !strings.Contains(out, "last_burst_ms=") || strings.Contains(out, "last_burst_ms=-1") {
		t.Errorf("census has no last burst time:\n%s", out)
	}
}

// TestCallDiagCountsVoiceAndTimesTheTap: the meter's arithmetic on a call
// whose voice arrived, with times under the test's control. A chunk gap is
// the longest wait between two chunks, and the voice frames are counted.
func TestCallDiagCountsVoiceAndTimesTheTap(t *testing.T) {
	t0 := time.Unix(1_765_000_000, 0)
	cs := trunking.CallStart{
		Grant:        trunking.Grant{CallID: 5, System: "s", Protocol: "p25", GroupID: 42},
		DeviceSerial: "tap-1",
	}
	d := newCallDiag(cs, 48_000, 7*time.Second, t0, callCarrier{})
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

	full := make([]complex64, 4800) // 0.1 s at full scale on I
	for i := range full {
		full[i] = 1
	}
	d.observeIQ(full, at(10))
	d.observeIQ(full, at(110))
	d.observeIQ(full, at(610)) // a 500 ms stall
	for _, ms := range []int{200, 220, 240} {
		d.noteVoice(at(ms))
	}
	var lost uint64 = 3
	rec := d.finish(trunking.CallEnd{Reason: trunking.EndReasonNormal}, func() uint64 { return lost }, carrierValues{}, at(900))

	tap := rec.Tap
	if tap.Chunks != 3 || tap.Samples != 14_400 || tap.Seconds != 0.3 {
		t.Errorf("tap counts = %d chunks %d samples %v s", tap.Chunks, tap.Samples, tap.Seconds)
	}
	if tap.MaxGapMs != 500 {
		t.Errorf("max_gap_ms = %d, want 500", tap.MaxGapMs)
	}
	if tap.FirstChunkMs == nil || *tap.FirstChunkMs != 10 || tap.LastChunkMs == nil || *tap.LastChunkMs != 610 {
		t.Errorf("first/last chunk = %v / %v", tap.FirstChunkMs, tap.LastChunkMs)
	}
	if tap.RMSDbFS == nil || *tap.RMSDbFS != 0 || tap.PeakDbFS == nil || *tap.PeakDbFS != 0 {
		t.Errorf("full-scale rms/peak = %v / %v, want 0 / 0 dBFS", tap.RMSDbFS, tap.PeakDbFS)
	}
	if tap.DroppedChunks == nil || *tap.DroppedChunks != 3 {
		t.Errorf("dropped_chunks = %v, want 3", tap.DroppedChunks)
	}
	o := rec.Outcome
	if !o.VoiceSeen || o.VoiceFrames != 3 || o.DurationMs != 900 {
		t.Errorf("outcome = %+v", o)
	}
	if o.FirstVoiceMs == nil || *o.FirstVoiceMs != 200 || o.LastVoiceMs == nil || *o.LastVoiceMs != 240 {
		t.Errorf("first/last voice = %v / %v", o.FirstVoiceMs, o.LastVoiceMs)
	}
	if o.NoVoiceWindowMs != 7000 {
		t.Errorf("no_voice_window_ms = %d", o.NoVoiceWindowMs)
	}
}

// A tap on the wideband engine's overlap-save bank says so in the record's
// log line and JSON; a DDC tap's line and JSON carry no converter.
func TestVoiceDiagLogsTapConverter(t *testing.T) {
	line := func(g sdr.TapGeometry) (string, string) {
		var rec VoiceDiagRecord
		rec.Tap.DDC = &g
		var b strings.Builder
		slog.New(slog.NewTextHandler(&b, nil)).Info("x", rec.logAttrs()...)
		j, err := json.Marshal(rec.Tap)
		if err != nil {
			t.Fatal(err)
		}
		return b.String(), string(j)
	}
	g := sdr.TapGeometry{PhysicalSerial: "AIRSPY-1", OffsetHz: 106_250, OutRateHz: 48_000}
	l, j := line(g)
	if strings.Contains(l, "converter") || strings.Contains(j, "converter") {
		t.Errorf("DDC tap reports a converter: %s / %s", l, j)
	}
	g.Converter = sdr.ConverterOverlapSave
	l, j = line(g)
	if !strings.Contains(l, "tap.converter=overlap-save") || !strings.Contains(j, `"converter":"overlap-save"`) {
		t.Errorf("shared tap's converter missing: %s / %s", l, j)
	}
}
