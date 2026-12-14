package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestWidebandControlHuntDaemon is #1412's Spotsylvania profile: eleven
// control-channel candidates and three voice taps on ONE 10 MS/s wideband
// SDR. control_hunt must build one control tap, not eleven, report its hunt
// through the scanner API, and keep the single-tuner hunter off the system
// (a role: control SDR would otherwise hunt the same channels too).
func TestWidebandControlHuntDaemon(t *testing.T) {
	p := filepath.Join(t.TempDir(), "wb.cfile")
	if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	sdr.Register(&sdr.MockDriver{Files: []string{p}})

	ccs := []uint32{851_250_000, 851_612_500, 852_000_000, 853_100_000, 854_000_000,
		855_000_000, 856_137_500, 857_000_000, 858_200_000, 858_487_500, 859_487_500}
	cfg := config.Default()
	cfg.SDR.SampleRate = 10_000_000
	cfg.SDR.Devices = []config.DeviceConfig{{Serial: "mock-00", Role: "wideband",
		CenterFreqHz: 855_368_750, VoiceTaps: 3, ControlHunt: true}}
	cfg.Trunking.Systems = []config.SystemConfig{{Name: "Spotsylvania", Protocol: "p25", ControlChannels: ccs}}
	cfg.Recordings.Dir = t.TempDir()
	cfg.Storage.Path = ""
	cfg.Storage.CCCacheFile = ""
	cfg.API.HTTPAddr = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config rejected: %v", err)
	}
	d, err := NewDaemon(cfg, "test-control-hunt", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)

	if len(d.widebandT2) != 1 {
		t.Fatalf("wideband engines = %d, want 1", len(d.widebandT2))
	}
	eng := d.widebandT2[0]
	if got := eng.Channels(); len(got) != 1 || got[0] != ccs[0] {
		t.Errorf("engine channels = %v, want one control tap on the first candidate %d", got, ccs[0])
	}
	st, ok := eng.ControlHunt()
	if !ok || st.System != "Spotsylvania" || len(st.Candidates) != len(ccs) || st.State != "hunting" {
		t.Errorf("ControlHunt() = %+v (ok=%v), want hunting Spotsylvania over %d candidates", st, ok, len(ccs))
	}
	if got := len(d.virtualVoiceTuners); got != 3 {
		t.Errorf("virtual voice taps = %d, want 3", got)
	}
	if left := cchuntSystems(d.systems, cfg.SDR.Devices); len(left) != 0 {
		t.Errorf("cchuntSystems = %v, want none: the wideband hunt owns the system", left)
	}

	rows := mergeWidebandSystems(nil, eng.ChannelHealth())
	if len(rows) != 1 || rows[0].State != "hunting" || rows[0].AttemptedFreqHz != ccs[0] ||
		rows[0].AttemptIndex != 1 || rows[0].TotalCandidates != len(ccs) {
		t.Errorf("scanner row = %+v, want hunting on %d, attempt 1 of %d", rows, ccs[0], len(ccs))
	}
}

// The single-tuner hunter keeps a system the wideband hunt does not own.
func TestCCHuntSystemsLeavesOtherSystems(t *testing.T) {
	systems := []trunking.System{
		{Name: "A", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{851_000_000}},
		{Name: "B", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{852_000_000}},
	}
	devs := []config.DeviceConfig{{Role: "wideband", ControlHunt: true, ControlSystem: "A"}}
	left := cchuntSystems(systems, devs)
	if len(left) != 1 || left[0].Name != "B" {
		t.Errorf("cchuntSystems = %v, want only B", left)
	}

	devs = []config.DeviceConfig{{Role: "wideband",
		ControlHunts: []config.ControlHuntConfig{{System: "A"}, {System: "B"}}}}
	left = cchuntSystems(systems, devs)
	if len(left) != 0 {
		t.Errorf("cchuntSystems with control_hunts = %v, want none", left)
	}
}

// TestWidebandControlHuntsDaemon wires control_hunts through config →
// daemon → wideband engine: two systems on one dongle must build two
// independent hunt taps and remove both systems from the single-tuner
// hunter.
func TestWidebandControlHuntsDaemon(t *testing.T) {
	p := filepath.Join(t.TempDir(), "wb2.cfile")
	if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	sdr.Register(&sdr.MockDriver{Files: []string{p}})

	cfg := config.Default()
	cfg.SDR.SampleRate = 10_000_000
	cfg.SDR.Devices = []config.DeviceConfig{{Serial: "mock-00", Role: "wideband",
		CenterFreqHz: 855_368_750, VoiceTaps: 4,
		ControlHunts: []config.ControlHuntConfig{{System: "A"}, {System: "B"}}}}
	cfg.Trunking.Systems = []config.SystemConfig{
		{Name: "A", Protocol: "p25", ControlChannels: []uint32{851_250_000, 852_000_000}},
		{Name: "B", Protocol: "p25", ControlChannels: []uint32{855_000_000, 856_137_500}},
	}
	cfg.Recordings.Dir = t.TempDir()
	cfg.Storage.Path = ""
	cfg.Storage.CCCacheFile = ""
	cfg.API.HTTPAddr = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config rejected: %v", err)
	}
	d, err := NewDaemon(cfg, "test-control-hunts", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)

	if len(d.widebandT2) != 1 {
		t.Fatalf("wideband engines = %d, want 1", len(d.widebandT2))
	}
	eng := d.widebandT2[0]
	if got := eng.Channels(); len(got) != 2 {
		t.Errorf("engine channels = %v, want two hunt taps", got)
	}
	sts := eng.ControlHunts()
	if len(sts) != 2 || sts[0].System != "A" || sts[1].System != "B" {
		t.Fatalf("ControlHunts() = %+v, want A then B", sts)
	}
	if left := cchuntSystems(d.systems, cfg.SDR.Devices); len(left) != 0 {
		t.Errorf("cchuntSystems = %v, want none: both systems are wideband-hunted", left)
	}
	rows := mergeWidebandSystems(nil, eng.ChannelHealth())
	if len(rows) != 2 {
		t.Fatalf("scanner rows = %+v, want one per hunted system", rows)
	}
	got := map[string]bool{rows[0].Name: true, rows[1].Name: true}
	if !got["A"] || !got["B"] {
		t.Errorf("scanner rows = %+v, want A and B", rows)
	}
}
