package conventional

import (
	"log/slog"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
)

// p25C4FMCallAt2400k is one keyed P25 Phase 1 radio (a short P25-shaped lead,
// then ldus LDUs carrying nac) modulated at 48 kHz and resampled to the
// scanner's SDR rate, at about -8 dBFS.
func p25C4FMCallAt2400k(t *testing.T, nac uint16, ldus int, seed int64) []complex64 {
	t.Helper()
	tx := demod.ModulateP25C4FM(append(randomDibits(960, seed), p25TransmissionDibits(t, nac, ldus, seed+1)...), dmrGateTestRate, 1800)
	iq := dmrAt2400k(tx)
	for i := range iq {
		iq[i] *= 0.4
	}
	return iq
}

// p25LSMCallAt2400k is p25C4FMCallAt2400k from a linear (LSM / CQPSK)
// transmitter. LSM sends canonical dibits 2 and 3 swapped (see
// TestNACDetectorCQPSK).
func p25LSMCallAt2400k(t *testing.T, nac uint16, ldus int, seed int64) []complex64 {
	t.Helper()
	d := append(randomDibits(960, seed), p25TransmissionDibits(t, nac, ldus, seed+1)...)
	onAir := make([]uint8, len(d))
	for i, v := range d {
		onAir[i] = [4]uint8{0, 1, 3, 2}[v&3]
	}
	iq := dmrAt2400k(demod.ModulatePiOver4DQPSK(onAir, dmrGateTestRate/4800, 8, 0.20, math.Pi/4))
	for i := range iq {
		iq[i] *= 0.4
	}
	return iq
}

// TestScannerP25ChannelWithoutNACIgnoresOtherSignals: a mode p25 channel with
// no nac used to squelch on carrier power alone, so any signal over
// squelch_dbfs (an analog FM carrier, another digital mode, a neighbour, an
// AGC-raised floor) opened a "p25" call and recorded it. Every other digital
// mode on the scan list opens on its own frames; a p25 channel now does too:
// with no nac it is a receive-any (F7E) NAC gate, P25 frames only.
func TestScannerP25ChannelWithoutNACIgnoresOtherSignals(t *testing.T) {
	rng := rand.New(rand.NewSource(71))
	for _, tc := range []struct {
		name string
		iq   func() []complex64
	}{
		{"analog FM 1 kHz tone, ±2.5 kHz, 1.4 kHz off", func() []complex64 { return fmToneCarrier(rng, 3, -1400, 1000, 2500) }},
		{"unmodulated carrier", func() []complex64 { return fmToneCarrier(rng, 3, 300, 0, 0) }},
		{"real air: the #1261 analog FM test tone", func() []complex64 { return readCS16Fixture(t, analogToneFixture) }},
		{"real air: an NXDN96 voice call", func() []complex64 { return readCS16Fixture(t, nxdn96VoiceFixture) }},
		{"real air: an NXDN96 control channel", func() []complex64 { return readCS16Fixture(t, nxdnCCFixture) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			iq := dmrAt2400k(tc.iq())
			if eng := runChannelLogged(t, Channel{Label: "P25", Mode: ModeP25}, iq, nil); eng.startCount() != 0 {
				t.Fatalf("opened %d p25 call(s) on a signal with no P25 frame in it", eng.startCount())
			}
		})
	}
}

// TestScannerP25ChannelWithoutNACOpensOnP25: the gate must not cost a P25
// call, whatever its NAC, from a C4FM or (with p25_phase1_demod_mode cqpsk)
// a linear transmitter.
func TestScannerP25ChannelWithoutNACOpensOnP25(t *testing.T) {
	for _, tc := range []struct {
		name  string
		demod string
		iq    []complex64
	}{
		{"C4FM, NAC 293", "", p25C4FMCallAt2400k(t, 0x293, 12, 81)},
		{"C4FM, NAC 4A5", "c4fm", p25C4FMCallAt2400k(t, 0x4A5, 12, 83)},
		{"CQPSK (LSM), NAC 293", "cqpsk", p25LSMCallAt2400k(t, 0x293, 12, 85)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := runChannelLogged(t, Channel{Label: "P25", Mode: ModeP25, P25Phase1DemodMode: tc.demod}, tc.iq, nil)
			if n := eng.startCount(); n != 1 {
				t.Fatalf("a P25 call opened %d call(s), want 1", n)
			}
			eng.mu.Lock()
			g := eng.starts[0]
			eng.mu.Unlock()
			if g.Protocol != "p25" || g.P25Phase1DemodMode != tc.demod {
				t.Errorf("grant protocol %q demod %q, want p25 / %q", g.Protocol, g.P25Phase1DemodMode, tc.demod)
			}
		})
	}
}

// A p25 channel held above squelch by something that is not P25 says so,
// once, like the other digital modes (#1261's gate-shut note).
func TestScannerP25ChannelSaysWhenASignalNeverOpensIt(t *testing.T) {
	rng := rand.New(rand.NewSource(73))
	iq := dmrAt2400k(fmToneCarrier(rng, 3, -1400, 1000, 2500))
	var buf syncBuffer
	eng := runChannelLogged(t, Channel{Label: "P25", Mode: ModeP25}, iq, slog.New(slog.NewTextHandler(&buf, nil)))
	if eng.startCount() != 0 {
		t.Fatalf("an analog FM tone opened %d p25 call(s)", eng.startCount())
	}
	out := buf.String()
	if n := strings.Count(out, "with no P25 frame sync and NID heard"); n != 1 {
		t.Fatalf("the note was logged %d times, want once:\n%s", n, out)
	}
	if !strings.Contains(out, "gate=P25") {
		t.Fatalf("the note does not name the gate:\n%s", out)
	}
}

// Another system's P25 on a nac channel is the filter doing its job: it
// skips the transmission without the "nothing heard" note.
func TestScannerP25ForeignNACLogsNoGateShutNote(t *testing.T) {
	var buf syncBuffer
	iq := p25C4FMCallAt2400k(t, 0x4A5, 18, 87) // 3.4 s, past gateShutNoteAfter
	eng := runChannelLogged(t, Channel{Label: "P25", Mode: ModeP25, NAC: 0x293, NACSet: true}, iq,
		slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if eng.startCount() != 0 {
		t.Fatalf("NAC 4A5 opened %d call(s) on the nac-293 channel", eng.startCount())
	}
	out := buf.String()
	if !strings.Contains(out, "P25 carrier with another NAC") {
		t.Fatalf("the foreign NAC was not logged, so the test did not exercise it:\n%s", out)
	}
	if strings.Contains(out, "call gate stayed shut") {
		t.Fatalf("a foreign NAC logged the gate-shut note:\n%s", out)
	}
}

// A p25 channel's gate extends only its own scan window, like the other
// digital modes' gates: a scan list with p25 channels on it no longer has
// every channel's visit stretched to nacMinDwell.
func TestP25GateDoesNotLengthenEveryVisit(t *testing.T) {
	s, err := New(Options{
		Tuner: &fakeTuner{}, IQ: &fakeIQ{}, Engine: &fakeEngine{}, Recorder: fakeRecorder{},
		DeviceSerial: "CONV-P25-DWELL",
		Channels: []Channel{
			{Label: "Fire", FrequencyHz: 154_000_000, Mode: "fm"},
			{Label: "P25 any", FrequencyHz: 155_752_500, Mode: ModeP25},
			{Label: "P25 293", FrequencyHz: 155_760_000, Mode: ModeP25, NAC: 0x293, NACSet: true},
		},
		SampleRateHz: amTestRate,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.opts.MinDwellPerChannel; got != 100*time.Millisecond {
		t.Fatalf("scan window = %v, want the 100 ms default (the p25 gates extend their own windows)", got)
	}
	for i := 1; i <= 2; i++ {
		gate, ok := s.detectorFor(i).(callGate)
		if !ok {
			t.Fatalf("channel %d: no call gate", i)
		}
		if gate.minDwell() != nacMinDwell {
			t.Errorf("channel %d: gate minDwell %v, want %v", i, gate.minDwell(), nacMinDwell)
		}
	}
}
