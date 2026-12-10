package main

import (
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/voice/composer"
)

// TestControlCarrierWatchFeedsTheClockCorrection is the daemon half of the
// clock correction (issue #1438): a wideband SDR's control channel reading
// reaches the tracker, and what the tracker establishes is what that SDR's
// voice taps are told. A single-tuner control SDR's reading does not: it has
// no voice taps of its own, and a `role: voice` SDR beside it has another
// reference.
func TestControlCarrierWatchFeedsTheClockCorrection(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	corr := composer.NewClockCorrection(quiet)
	d := &Daemon{clockCorr: corr}
	var order []string
	w := &controlCarrierWatch{
		log: quiet,
		track: func(serial string, freqHz uint32, hz float64, sym *composer.ControlSymbolTiming, now time.Time) {
			order = append(order, "track:"+serial)
			corr.NoteControl(serial, freqHz, hz, sym, now)
		},
		note: func(serial string, _ uint32, _ float64, _ *composer.ControlSymbolTiming) {
			order = append(order, "note:"+serial)
		},
	}
	const cc = 770_106_250
	off := 4.4e-6 * cc
	wide := controlCarrierReading{serial: "AIRSPY-1", system: "county", freqHz: cc, offsetHz: off,
		symPPM: 4.3, symSpanS: 30, symErrPPM: 0.3, haveSym: true, wideband: true}
	single := wide
	single.serial, single.wideband = "RTL-CC", false

	now := time.Unix(1_800_000_000, 0)
	w.poll([]controlCarrierReading{wide, single}, now)
	if len(order) != 0 {
		t.Fatalf("a lock's first reading was handed on: %v", order)
	}
	if _, on := d.clockErrorOf("AIRSPY-1")(); on {
		t.Fatal("a correction before any settled reading")
	}
	w.poll([]controlCarrierReading{wide, single}, now.Add(controlCarrierPoll))

	// The tracker hears the wideband reading before the clock watcher does,
	// so a warning that reading raises can say the taps already follow.
	if want := []string{"track:AIRSPY-1", "note:AIRSPY-1", "note:RTL-CC"}; !reflect.DeepEqual(order, want) {
		t.Errorf("readings handed on as %v, want %v", order, want)
	}
	ppm, on := d.clockErrorOf("AIRSPY-1")()
	if !on || math.Abs(ppm-4.4) > 1e-6 {
		t.Errorf("AIRSPY-1's taps are told %.3f ppm (established %v), want 4.4", ppm, on)
	}
	if ppm, on := d.clockErrorOf("RTL-CC")(); on {
		t.Errorf("a single-tuner control SDR's reading established %.2f ppm", ppm)
	}
	if ppm, on := d.clockErrorOf("AIRSPY-2")(); on {
		t.Errorf("another SDR's taps are told %.2f ppm", ppm)
	}
}

// sdr.clock_correction is on unless it is set false, and switched off the
// daemon's tracker establishes nothing.
func TestClockCorrectionConfigSwitch(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name string
		set  *bool
		want bool
	}{{"unset", nil, true}, {"true", &yes, true}, {"false", &no, false}} {
		var cfg config.Config
		cfg.SDR.ClockCorrection = tc.set
		if got := clockCorrectionOn(cfg); got != tc.want {
			t.Errorf("%s: clockCorrectionOn = %v, want %v", tc.name, got, tc.want)
		}
		corr := newClockCorrection(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		const cc = 770_106_250
		corr.NoteControl("AIRSPY-1", cc, 4.4e-6*cc, &composer.ControlSymbolTiming{PPM: 4.4, SpanSeconds: 30, ErrPPM: 0.3}, time.Now())
		if _, on := corr.PPM("AIRSPY-1"); on != tc.want {
			t.Errorf("%s: a reading with both witnesses established a correction = %v, want %v", tc.name, on, tc.want)
		}
	}
}

// sdr.clock_correction is hot-reloadable, like log.voice_diagnostics: it is
// the A/B switch for a symptom that is live, and a restart would clear what
// the control channel had established.
func TestDaemonReloadTogglesClockCorrection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(reloadInitialYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load initial: %v", err)
	}
	d, err := NewDaemonWithPath(cfg, path, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	const cc = 770_106_250
	sym := &composer.ControlSymbolTiming{PPM: 4.4, SpanSeconds: 30, ErrPPM: 0.3}
	read := func() { d.clockCorr.NoteControl("AIRSPY-1", cc, 4.4e-6*cc, sym, time.Now()) }
	read()
	if _, on := d.clockErrorOf("AIRSPY-1")(); !on {
		t.Fatal("with the key unset, a reading with both witnesses established nothing")
	}

	off := reloadInitialYAML + "sdr:\n  clock_correction: false\n"
	if err := os.WriteFile(path, []byte(off), 0o644); err != nil {
		t.Fatal(err)
	}
	summary, err := d.Reload()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !strings.Contains(summary, "sdr.clock_correction") {
		t.Errorf("applied list %q lacks sdr.clock_correction", summary)
	}
	if ppm, on := d.clockErrorOf("AIRSPY-1")(); on {
		t.Errorf("after reloading clock_correction: false the taps are still told %.2f ppm", ppm)
	}
	read()
	if _, on := d.clockErrorOf("AIRSPY-1")(); on {
		t.Error("switched off, a reading established a correction")
	}

	if err := os.WriteFile(path, []byte(reloadInitialYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	read()
	if _, on := d.clockErrorOf("AIRSPY-1")(); !on {
		t.Error("after removing the key, a reading with both witnesses established nothing")
	}
}
