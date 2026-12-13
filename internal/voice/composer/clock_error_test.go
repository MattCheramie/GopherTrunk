package composer

import (
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// trunkedAt is one trunked call's carrier reading, ppm off at freqHz.
func trunkedAt(freqHz uint32, ppm float64) clockReading {
	return clockReading{ppm: ppm, hz: ppm * float64(freqHz) / 1e6, freqHz: freqHz, trunked: true}
}

// scanAt is the same for a scan-list call (no control channel behind it).
func scanAt(freqHz uint32, ppm float64) clockReading {
	r := trunkedAt(freqHz, ppm)
	r.trunked = false
	return r
}

// feed observes the readings a second apart and returns the verdicts, one
// per reading (nil where there was none).
func feed(w *clockWatch, serial string, at time.Time, rs ...clockReading) []*clockVerdict {
	out := make([]*clockVerdict, len(rs))
	for i, r := range rs {
		if v, ok := w.observe(serial, r, at.Add(time.Duration(i)*time.Second)); ok {
			out[i] = &v
		}
	}
	return out
}

func verdicts(vs []*clockVerdict) int {
	n := 0
	for _, v := range vs {
		if v != nil {
			n++
		}
	}
	return n
}

// TestClockWatchWarnsWhenAnSDRsCallsAgree is issue #1438's rig as numbers:
// an Airspy Mini about +4.4 ppm off, three calls on three voice channels of
// a 770 MHz site. The first two are not evidence; the third is.
func TestClockWatchWarnsWhenAnSDRsCallsAgree(t *testing.T) {
	var w clockWatch
	t0 := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	got := feed(&w, "AIRSPY-1", t0,
		trunkedAt(771_956_250, 4.41),
		trunkedAt(773_031_250, 4.52),
		trunkedAt(772_106_250, 4.33))
	if got[0] != nil || got[1] != nil {
		t.Fatalf("a verdict after %d call(s); one call may be its transmitter", 1+boolInt(got[0] == nil))
	}
	v := got[2]
	if v == nil {
		t.Fatal("no verdict after three calls that agree on +4.4 ppm")
	}
	if v.calls != 3 || v.ppm != 4.41 {
		t.Errorf("verdict = %+v, want 3 calls and their median, 4.41 ppm", *v)
	}
	if v.hz < 3300 || v.hz > 3500 {
		t.Errorf("verdict hz = %.0f, want about 3400", v.hz)
	}
	want := []uint32{771_956_250, 772_106_250, 773_031_250}
	if len(v.freqsHz) != 3 || v.freqsHz[0] != want[0] || v.freqsHz[1] != want[1] || v.freqsHz[2] != want[2] {
		t.Errorf("verdict frequencies = %v, want %v in order", v.freqsHz, want)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TestClockWatchStaysQuiet: what is not evidence of an SDR's clock.
func TestClockWatchStaysQuiet(t *testing.T) {
	const f = 771_956_250
	for _, tc := range []struct {
		name string
		rs   []clockReading
	}{
		// 0.9 ppm at 770 MHz is under 700 Hz: every receiver's fine loop
		// pulls that in, and it is within a consumer TCXO's tolerance.
		{"an offset the fine loops pull in", []clockReading{
			trunkedAt(f, 0.9), trunkedAt(f, 0.8), trunkedAt(f, 0.95), trunkedAt(f, 0.9), trunkedAt(f, 0.85)}},
		// Calls that do not agree are not one clock.
		{"calls that disagree", []clockReading{
			trunkedAt(f, 4.4), trunkedAt(f, 8.2), trunkedAt(f, 1.9), trunkedAt(f, 4.4), trunkedAt(f, 6.9)}},
		// One good call among garbage readings.
		{"two calls", []clockReading{trunkedAt(f, 4.4), trunkedAt(f, 4.5)}},
		// A scan-list channel is one frequency and quite possibly one
		// handheld, which may itself be a few ppm off.
		{"one scan-list frequency", []clockReading{
			scanAt(f, 4.4), scanAt(f, 4.5), scanAt(f, 4.4), scanAt(f, 4.45), scanAt(f, 4.4)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w clockWatch
			if n := verdicts(feed(&w, "SDR", time.Now(), tc.rs...)); n != 0 {
				t.Errorf("%d verdict(s), want none", n)
			}
		})
	}
}

// TestClockWatchCountsScanListCallsAcrossFrequencies: scan-list calls are
// evidence once they span two frequencies (two transmitters), and a
// trunked system's calls on one voice channel are evidence as they are (a
// site's repeater is held far tighter than any SDR).
func TestClockWatchCountsScanListCallsAcrossFrequencies(t *testing.T) {
	var w clockWatch
	got := feed(&w, "SDR", time.Now(),
		scanAt(462_562_500, 3.1), scanAt(462_562_500, 3.2), scanAt(467_712_500, 3.0))
	if got[2] == nil {
		t.Error("no verdict for scan-list calls on two frequencies that agree on +3.1 ppm")
	}
	var one clockWatch
	const f = 771_956_250
	got = feed(&one, "SDR", time.Now(), trunkedAt(f, 4.4), trunkedAt(f, 4.5), trunkedAt(f, 4.4))
	if got[2] == nil {
		t.Error("no verdict for three trunked calls on one voice channel")
	}
}

// TestClockWatchAgreementAllowsForVHF: at 155 MHz one ppm is 155 Hz, less
// than one call's measurement moves by, so agreement there is in hertz.
func TestClockWatchAgreementAllowsForVHF(t *testing.T) {
	const f = 155_000_000
	hz := func(h float64) clockReading {
		return clockReading{ppm: h / f * 1e6, hz: h, freqHz: f, trunked: true}
	}
	var w clockWatch
	// 1100 / 1250 / 1300 Hz: 7.1 to 8.4 ppm, a spread of 1.3 ppm.
	if got := feed(&w, "SDR", time.Now(), hz(1100), hz(1300), hz(1250)); got[2] == nil {
		t.Error("no verdict for VHF calls within 200 Hz of each other")
	}
	var far clockWatch
	if got := feed(&far, "SDR", time.Now(), hz(1100), hz(2100), hz(1500)); verdicts(got) != 0 {
		t.Error("a verdict for VHF calls 1 kHz apart")
	}
}

// TestClockWatchWarnsOncePerError: a warned SDR stays quiet while nothing
// changes, speaks again after clockRewarn, when the error moves, and when
// it comes back after a spell on frequency. Another SDR's calls are its
// own.
func TestClockWatchWarnsOncePerError(t *testing.T) {
	const f = 771_956_250
	t0 := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	var w clockWatch
	off := []clockReading{trunkedAt(f, 4.4), trunkedAt(f, 4.5), trunkedAt(f, 4.4), trunkedAt(f, 4.45), trunkedAt(f, 4.4)}
	if n := verdicts(feed(&w, "A", t0, off...)); n != 1 {
		t.Fatalf("%d verdicts over five agreeing calls, want 1", n)
	}
	if n := verdicts(feed(&w, "A", t0.Add(time.Hour), off...)); n != 0 {
		t.Errorf("%d verdicts an hour later with nothing changed, want 0", n)
	}
	// The other SDR has had no calls of its own.
	if got := feed(&w, "B", t0.Add(time.Hour), off[:2]...); verdicts(got) != 0 {
		t.Error("SDR B warned on two calls: SDR A's were counted for it")
	}
	if got := feed(&w, "B", t0.Add(time.Hour), off[2]); got[0] == nil {
		t.Error("SDR B did not warn on its own third call")
	}
	if n := verdicts(feed(&w, "A", t0.Add(clockRewarn+time.Minute), off[0])); n != 1 {
		t.Errorf("%d verdicts after the re-warn interval, want 1", n)
	}
	// The error moves (warm-up drift, or a wrong-way correction): the
	// window has to agree on the new value first, then it is news.
	moved := []clockReading{trunkedAt(f, 8.8), trunkedAt(f, 8.9), trunkedAt(f, 8.8), trunkedAt(f, 8.85), trunkedAt(f, 8.8)}
	got := feed(&w, "A", t0.Add(clockRewarn+time.Hour), moved...)
	if verdicts(got) != 1 {
		t.Errorf("%d verdicts after the error moved to +8.8 ppm, want 1", verdicts(got))
	}
	// Calibrated: calls sit on frequency, nothing is said, and a later
	// error is reported afresh.
	on := []clockReading{trunkedAt(f, 0.1), trunkedAt(f, -0.1), trunkedAt(f, 0.05), trunkedAt(f, 0), trunkedAt(f, 0.1)}
	if n := verdicts(feed(&w, "A", t0.Add(clockRewarn+2*time.Hour), on...)); n != 0 {
		t.Errorf("%d verdicts on frequency, want 0", n)
	}
	if n := verdicts(feed(&w, "A", t0.Add(clockRewarn+3*time.Hour), moved...)); n != 1 {
		t.Errorf("%d verdicts when the error came back, want 1", n)
	}
}

// TestClockRemedyFollowsTheDriver: sdr.ppm is applied by some drivers and
// ignored by others. Issue #1438's reporter runs Airspy Minis, where the
// fix was airspy_calibrate; telling them to set ppm sends them nowhere.
func TestClockRemedyFollowsTheDriver(t *testing.T) {
	for _, driver := range []string{"airspy", "hydrasdr", "airspyhf", "hackrf", "ka9qradio", "sidecar"} {
		r := clockRemedy(driver, 4.4)
		if !strings.Contains(r, "sdr.ppm has no effect") {
			t.Errorf("%s: remedy does not say sdr.ppm has no effect: %s", driver, r)
		}
		if strings.Contains(r, "set this SDR's ppm") {
			t.Errorf("%s: remedy tells the operator to set ppm: %s", driver, r)
		}
	}
	if r := clockRemedy("airspy", 4.4); !strings.Contains(r, "airspy_calibrate") || !strings.Contains(r, "4400 ppb") {
		t.Errorf("airspy remedy = %q, want airspy_calibrate and 4400 ppb", r)
	}
	for _, driver := range []string{"rtlsdr", "rtltcp", "soapyremote", "iio", ""} {
		r := clockRemedy(driver, -4.4)
		if !strings.Contains(r, "ppm to about 4 or -4") {
			t.Errorf("%q: remedy = %q, want the ppm to set", driver, r)
		}
	}
	// Never "about 0": under half a ppm rounds up to the smallest step.
	if r := clockRemedy("rtlsdr", 0.3); !strings.Contains(r, "about 1 or -1") {
		t.Errorf("remedy for 0.3 ppm = %q, want about 1", r)
	}
}

// TestComposerWarnsWhenAnSDRsCallsAllSitOffFrequency runs issue #1438's
// rig through the composer with voice diagnostics OFF, the way a daemon
// runs by default: P25 Phase 2 calls on three voice channels of one
// physical SDR, each carrier +3.4 kHz off. The reporter needed raw IQ and
// an FFT to find that. Now the third call says so: one WARN that names the
// SDR, the error in ppm, and a remedy that works on its driver. A fourth
// call does not repeat it.
func TestComposerWarnsWhenAnSDRsCallsAllSitOffFrequency(t *testing.T) {
	const (
		rateHz = 48_000
		offHz  = 3400
		line   = "this SDR's clock looks off"
	)
	dibits, _ := buildP25P2AirVoiceStream(3, [2]int{-1, 900_000})
	iq := keyUpIQ(demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20), rateHz, 200, offHz, 20)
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
	c, logs, stop := diagComposer(t, src, &fakeEngine{}, bus, 30*time.Second, rateHz, func(o *Options) {
		o.VoiceDiagnostics = false
		o.SDRPPM = func(serial string) (int, bool) { return 0, serial == "AIRSPY-1" }
		o.SDRDriver = func(serial string) string {
			if serial == "AIRSPY-1" {
				return "airspy"
			}
			return ""
		}
	})
	defer stop()

	chainOf := func() *chain {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.chains["VOICE-1"]
	}
	grant := func(i int) trunking.Grant {
		g := p25p2DiagGrant()
		g.CallID = uint64(77 + i)
		g.FrequencyHz = []uint32{771_956_250, 773_031_250, 772_106_250}[i%3]
		return g
	}
	start := func(i int) {
		t.Helper()
		bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
			Grant: grant(i), DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
		waitFor(t, 5*time.Second, func() bool { return chainOf() != nil })
	}
	// measureAndEnd feeds the call its key-up, waits for its receiver to
	// have measured the carrier, and ends the call as the engine would.
	measureAndEnd := func(i int) {
		t.Helper()
		ch := chainOf()
		for _, iq := range chunks {
			src.SendIQ(iq)
		}
		waitFor(t, 30*time.Second, func() bool { _, ok := ch.reading.load(); return ok })
		bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
			Grant: grant(i), DeviceSerial: "VOICE-1", Reason: trunking.EndReasonNormal, EndedAt: time.Now()}})
		waitFor(t, 5*time.Second, func() bool { return chainOf() == nil })
	}
	warnings := func() []string {
		var out []string
		for _, l := range strings.Split(logs.String(), "\n") {
			if strings.Contains(l, line) {
				out = append(out, l)
			}
		}
		return out
	}

	start(0)
	measureAndEnd(0)
	start(1)
	measureAndEnd(1)
	// The composer handles bus events in order, so once the third call's
	// chain is up the second call's end has been dealt with in full.
	start(2)
	if w := warnings(); len(w) != 0 {
		t.Fatalf("warned after two calls, which is not yet evidence:\n%s", strings.Join(w, "\n"))
	}
	measureAndEnd(2)
	start(3)
	w := warnings()
	if len(w) != 1 {
		t.Fatalf("%d clock warnings after three calls +3.4 kHz off, want 1:\n%s", len(w), logs.String())
	}
	for _, want := range []string{"level=WARN", "sdr=AIRSPY-1", "calls=3", "carrier_offset_ppm=4.",
		"freqs_mhz=771.95625,772.10625,773.03125", "ppm_configured=0", "driver=airspy",
		"sdr.ppm has no effect on this driver", "airspy_calibrate"} {
		if !strings.Contains(w[0], want) {
			t.Errorf("the warning is missing %q:\n%s", want, w[0])
		}
	}
	measureAndEnd(3)
	start(4)
	if w := warnings(); len(w) != 1 {
		t.Errorf("%d clock warnings after a fourth call with nothing changed, want still 1", len(w))
	}
}

// TestP25Phase2CarrierReadingIsTheCarriersNotTheNoiseAfterIt: a voice chain
// outlives its transmission by the voice hangtime, and in that time the
// Phase 2 carrier loop runs on noise and its estimate walks. The call's
// last reading is what the record and the SDR clock verdict take, so it
// has to be the one made on the carrier: 4 s of noise after a carrier
// +3.4 kHz off must leave the reading where the carrier left it.
func TestP25Phase2CarrierReadingIsTheCarriersNotTheNoiseAfterIt(t *testing.T) {
	const (
		rateHz = 48_000
		offHz  = 3400
		tailS  = 4
	)
	dibits, _ := buildP25P2AirVoiceStream(3, [2]int{-1, 900_000})
	call := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	// The same call followed by silence: keyUpIQ lays its noise over all
	// of it, at the level it had under the carrier.
	withTail := append(append([]complex64{}, call...), make([]complex64, tailS*rateHz)...)
	iq := keyUpIQ(withTail, rateHz, 200, offHz, 20)
	// keyUpIQ sets its noise from the mean power, which the silent tail
	// lowered; that is the same for both runs below, and 20 dB under the
	// carrier or 27 dB under it makes no difference to what is tested.
	carrierEnd := 200*rateHz/1000 + len(call)

	run := func(samples []complex64) float64 {
		t.Helper()
		const chunk = 4096
		var chunks [][]complex64
		for i := 0; i < len(samples); i += chunk {
			chunks = append(chunks, samples[i:min(i+chunk, len(samples))])
		}
		src := newFakeSource()
		src.chBuf = len(chunks) + 1
		bus := events.NewBus(8)
		c, _, stop := diagComposer(t, src, &fakeEngine{}, bus, 30*time.Second, rateHz, func(o *Options) {
			o.VoiceDiagnostics = false
		})
		defer stop()
		g := p25p2DiagGrant()
		bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
			Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
		var ch *chain
		waitFor(t, 5*time.Second, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			ch = c.chains["VOICE-1"]
			return ch != nil
		})
		for _, x := range chunks {
			src.SendIQ(x)
		}
		// Every chunk taken off the stream, then the call ended: the chain
		// finishes the chunk it holds before it sees the cancel.
		waitFor(t, 60*time.Second, func() bool {
			src.mu.Lock()
			defer src.mu.Unlock()
			return len(src.chs[len(src.chs)-1]) == 0
		})
		bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
			Grant: g, DeviceSerial: "VOICE-1", Reason: trunking.EndReasonNormal, EndedAt: time.Now()}})
		waitFor(t, 5*time.Second, func() bool { return len(c.ActiveChains()) == 0 })
		// handleEnd has the chain drained once the next event is handled.
		bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
			Grant: g, DeviceSerial: "VOICE-1", StartedAt: time.Now()}})
		waitFor(t, 5*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
		hz, ok := ch.reading.load()
		if !ok {
			t.Fatal("the chain measured no carrier")
		}
		return hz
	}

	onCarrier := run(iq[:carrierEnd])
	afterNoise := run(iq)
	t.Logf("carrier +%d Hz: read %+.0f Hz at the end of the carrier, %+.0f Hz after %d s of noise", offHz, onCarrier, afterNoise, tailS)
	if d := onCarrier - offHz; d < -100 || d > 100 {
		t.Fatalf("read %+.0f Hz on the carrier, want %d ± 100", onCarrier, offHz)
	}
	if d := afterNoise - onCarrier; d < -10 || d > 10 {
		t.Errorf("the reading moved %+.0f Hz in the %d s of noise after the carrier; the call's last reading must be the carrier's", d, tailS)
	}
}
