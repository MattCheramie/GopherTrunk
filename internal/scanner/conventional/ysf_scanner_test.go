package conventional

import (
	"log/slog"
	"math/rand"
	"strings"
	"testing"
)

// TestScannerYSFAnalogCarrierOpensNoCall is the issue #1261 field report of
// 11 Nov: a `ysf` scan-list channel opened a call on a carrier that was an
// analog FM 1 kHz test tone, and the chain recorded nothing ("No actual
// sound was detected"). On power alone any carrier opened a "ysf" call;
// with the frame-sync gate it must not.
func TestScannerYSFAnalogCarrierOpensNoCall(t *testing.T) {
	rng := rand.New(rand.NewSource(31))
	iq := dmrAt2400k(fmToneCarrier(rng, 3, -1400, 1000, 2500))
	for i := range iq {
		iq[i] *= 0.4
	}
	if eng := runModeChannel(t, ModeYSF, iq); eng.startCount() != 0 {
		t.Fatalf("an analog FM tone opened %d ysf call(s); the scanner must move on", eng.startCount())
	}
}

// TestScannerYSFCallStillOpens: the gate must not cost a real call.
func TestScannerYSFCallStillOpens(t *testing.T) {
	rng := rand.New(rand.NewSource(32))
	iq := dmrAt2400k(modulateYSF(rng, ysfCallDibits(t, rng, 20)))
	for i := range iq {
		iq[i] *= 0.4
	}
	if eng := runModeChannel(t, ModeYSF, iq); eng.startCount() != 1 {
		t.Fatalf("a System Fusion call opened %d call(s), want 1", eng.startCount())
	}
}

// TestScannerYSFChannelSaysWhenASignalNeverOpensIt is the #1261 report of
// 19 Dec: a System Fusion radio keyed beside a `ysf` channel, the gate never
// opened, and the log said nothing at all, so the reporter could not tell a
// signal had been there. A channel whose squelch a signal holds open for
// seconds while its gate stays shut must say so, once.
func TestScannerYSFChannelSaysWhenASignalNeverOpensIt(t *testing.T) {
	rng := rand.New(rand.NewSource(31))
	iq := dmrAt2400k(fmToneCarrier(rng, 3, -1400, 1000, 2500))
	for i := range iq {
		iq[i] *= 0.4
	}
	var buf syncBuffer
	eng := runModeChannelLogged(t, ModeYSF, iq, slog.New(slog.NewTextHandler(&buf, nil)))
	if eng.startCount() != 0 {
		t.Fatalf("an analog FM tone opened %d ysf call(s)", eng.startCount())
	}
	out := buf.String()
	if n := strings.Count(out, "with no System Fusion frame sync heard"); n != 1 {
		t.Fatalf("the note was logged %d times, want once:\n%s", n, out)
	}
	if !strings.Contains(out, "gate=YSF") || !strings.Contains(out, "freq_hz=442387500") {
		t.Fatalf("the note does not name the channel and gate:\n%s", out)
	}
}

// TestScannerYSFCallLogsNoGateNote: a real call opens the gate, so the
// channel has nothing to explain.
func TestScannerYSFCallLogsNoGateNote(t *testing.T) {
	rng := rand.New(rand.NewSource(32))
	iq := dmrAt2400k(modulateYSF(rng, ysfCallDibits(t, rng, 20)))
	for i := range iq {
		iq[i] *= 0.4
	}
	var buf syncBuffer
	eng := runModeChannelLogged(t, ModeYSF, iq, slog.New(slog.NewTextHandler(&buf, nil)))
	if eng.startCount() != 1 {
		t.Fatalf("a System Fusion call opened %d call(s), want 1", eng.startCount())
	}
	if strings.Contains(buf.String(), "call gate stayed shut") {
		t.Fatalf("a call that opened the gate logged the gate-shut note:\n%s", buf.String())
	}
}
