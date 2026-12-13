package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/voice/composer"
)

// TestControlCarrierWatchLogsALockOnceAndWhenItMoves pins the control
// channel carrier line (issue #1438): nothing on a lock's first reading
// (the carrier loops may still be pulling in), one line on the second, one
// more when the symbol timing has ten seconds of lock behind it, another
// only when the carrier has moved, and a fresh line for the next lock.
// Every settled reading goes to the clock watcher, logged or not.
func TestControlCarrierWatchLogsALockOnceAndWhenItMoves(t *testing.T) {
	var buf bytes.Buffer
	type noted struct {
		serial          string
		hz, sym, symErr float64
		haveSym         bool
	}
	var notes []noted
	w := &controlCarrierWatch{
		log: slog.New(slog.NewTextHandler(&buf, nil)),
		ppm: func(serial string) (int, bool) { return 0, serial == "AIRSPY-1" },
		note: func(serial string, _ uint32, hz float64, sym *composer.ControlSymbolTiming) {
			n := noted{serial: serial, hz: hz, haveSym: sym != nil}
			if sym != nil {
				n.sym, n.symErr = sym.PPM, sym.ErrPPM
			}
			notes = append(notes, n)
		},
	}
	lines := func() int { return strings.Count(buf.String(), "control channel carrier") }
	now := time.Unix(1_700_000_000, 0)
	step := func(r ...controlCarrierReading) {
		now = now.Add(controlCarrierPoll)
		w.poll(r, now)
	}
	cc := controlCarrierReading{serial: "AIRSPY-1", system: "county", freqHz: 770_106_250, offsetHz: 3390}

	step(cc)
	if lines() != 0 || len(notes) != 0 {
		t.Fatalf("first reading of a lock: %d lines, %d notes, want none", lines(), len(notes))
	}
	step(cc)
	if lines() != 1 || len(notes) != 1 {
		t.Fatalf("second reading: %d lines, %d notes, want 1 and 1\n%s", lines(), len(notes), buf.String())
	}
	out := buf.String()
	for _, want := range []string{"sdr=AIRSPY-1", "system=county", "freq_hz=770106250", "carrier_offset_hz=3390", "carrier_offset_ppm=4.4", "ppm_configured=0"} {
		if !strings.Contains(out, want) {
			t.Errorf("line lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "symbol_timing_ppm=") {
		t.Errorf("symbol timing printed before it was measured:\n%s", out)
	}

	cc.offsetHz = 3410 // jitter
	step(cc)
	step(cc)
	if lines() != 1 {
		t.Fatalf("an unchanged carrier logged %d lines, want 1", lines())
	}
	if len(notes) != 3 {
		t.Errorf("%d notes after three settled readings, want 3", len(notes))
	}

	// A first symbol timing reading over a few seconds is handed on, but is
	// not worth a line of its own.
	cc.symPPM, cc.symSpanS, cc.symErrPPM, cc.haveSym = 3.9, 4.2, 2.1, true
	step(cc)
	if lines() != 1 {
		t.Fatalf("a %.1f s symbol timing reading logged a line of its own:\n%s", cc.symSpanS, buf.String())
	}
	if last := notes[len(notes)-1]; !last.haveSym || last.sym != 3.9 {
		t.Errorf("the clock watcher was not handed the short reading: %+v", last)
	}

	cc.symPPM, cc.symSpanS, cc.symErrPPM, cc.haveSym = 4.37, 30, 0.4, true
	step(cc)
	if lines() != 2 || !strings.Contains(buf.String(), "symbol_timing_ppm=4.37") || !strings.Contains(buf.String(), "symbol_timing_span_s=30") ||
		!strings.Contains(buf.String(), "symbol_timing_err_ppm=0.4") {
		t.Fatalf("a symbol timing reading over 30 s should add one line with its error estimate, got %d:\n%s", lines(), buf.String())
	}
	if last := notes[len(notes)-1]; !last.haveSym || last.sym != 4.37 || last.symErr != 0.4 {
		t.Errorf("the clock watcher was not handed the symbol timing: %+v", last)
	}

	// The SDR warms up and the carrier walks 600 Hz: a new line, but not
	// before a minute has passed since the last one.
	cc.offsetHz = 2800
	step(cc)
	if lines() != 2 {
		t.Fatalf("a moved carrier logged again %s after the last line", controlCarrierPoll)
	}
	for i := 0; i < int(controlCarrierRelog/controlCarrierPoll); i++ {
		step(cc)
	}
	if lines() != 3 || !strings.Contains(buf.String(), "carrier_offset_hz=2800") {
		t.Fatalf("a carrier that moved 600 Hz logged %d lines, want 3:\n%s", lines(), buf.String())
	}

	// One poll catches the receiver's estimate a quarter of the symbol rate
	// away (the TETRA estimator's ambiguity, #815) and the next finds it
	// back: the carrier did not move, and no line says it did. A jump that
	// two polls in a row agree on is a move.
	for i := 0; i < int(controlCarrierRelog/controlCarrierPoll); i++ {
		step(cc)
	}
	blip := cc
	blip.offsetHz = cc.offsetHz + 4500
	step(blip)
	step(cc)
	step(blip)
	step(cc)
	if lines() != 3 {
		t.Fatalf("a one-poll jump of the estimate logged a line (%d in all, want 3):\n%s", lines(), buf.String())
	}
	step(blip)
	step(blip)
	if lines() != 4 || !strings.Contains(buf.String(), "carrier_offset_hz=7300") {
		t.Fatalf("a jump two polls agree on logged %d lines, want 4:\n%s", lines(), buf.String())
	}
	for i := 0; i < int(controlCarrierRelog/controlCarrierPoll); i++ {
		step(cc)
	}
	if lines() != 5 {
		t.Fatalf("the carrier coming back logged %d lines, want 5:\n%s", lines(), buf.String())
	}

	// The lock is lost (no reading), then found again: reported afresh.
	step()
	step(cc)
	step(cc)
	if lines() != 6 {
		t.Fatalf("a new lock logged %d lines in all, want 6", lines())
	}

	// A second SDR's control channel is its own lock.
	other := controlCarrierReading{serial: "RTL-2", system: "city", freqHz: 154_250_000, offsetHz: -120}
	step(cc, other)
	step(cc, other)
	if lines() != 7 || !strings.Contains(buf.String(), "sdr=RTL-2") {
		t.Fatalf("a second SDR's control channel: %d lines, want 7:\n%s", lines(), buf.String())
	}
	if strings.Contains(strings.Split(buf.String(), "sdr=RTL-2")[1], "ppm_configured") {
		t.Errorf("ppm_configured printed for an SDR whose ppm is unknown")
	}
}
