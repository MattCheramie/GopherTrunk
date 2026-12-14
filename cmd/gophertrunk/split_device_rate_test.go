package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// TestControlAndWidebandOnTheirOwnSampleRates is #1411's split: a narrow
// control SDR (an Airspy Mini tops out at 6 MS/s) hunts the control channel
// at its own 2.5 MS/s while a voice-only wideband SDR (an Airspy R2) covers
// the whole trunked span at its own 10 MS/s, with no fixed channels. Every
// consumer of each SDR must be built from that SDR's rate, not the shared
// sdr.sample_rate: the control decoder's down-converter and its reacquire
// rate, the wideband engine's DDC bank, and the virtual voice taps' window
// (a grant at the span's edge is outside a 2.4 MS/s window but inside 10).
func TestControlAndWidebandOnTheirOwnSampleRates(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for i := 0; i < 2; i++ {
		p := filepath.Join(dir, "split"+string(rune('0'+i))+".cfile")
		if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
			t.Fatalf("write mock IQ: %v", err)
		}
		files = append(files, p)
	}
	sdr.Register(&sdr.MockDriver{Files: files})

	const (
		shared   = 2_400_000
		ctrlRate = 2_500_000
		wbRate   = 10_000_000
		centerHz = 855_368_750
		// Spotsylvania's band edges: 4.1 MHz from the wideband centre.
		edgeHz = 859_487_500
		lowHz  = 851_250_000
	)
	cfg := config.Default()
	cfg.SDR.SampleRate = shared
	cfg.SDR.Devices = []config.DeviceConfig{
		{Serial: "mock-00", Role: "control", SampleRate: ctrlRate},
		{Serial: "mock-01", Role: "wideband", SampleRate: wbRate, CenterFreqHz: centerHz, VoiceTaps: 3},
	}
	cfg.Trunking.Systems = []config.SystemConfig{{
		Name:            "Spotsylvania",
		Protocol:        "p25",
		ControlChannels: []uint32{856_137_500},
	}}
	cfg.Recordings.Dir = t.TempDir()
	cfg.Storage.Path = ""
	cfg.Storage.CCCacheFile = ""
	cfg.API.HTTPAddr = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config rejected: %v", err)
	}

	d, err := NewDaemon(cfg, "test-split-device-rate", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)

	if d.ccDecoder == nil {
		t.Fatal("no control-channel decoder built for the control SDR")
	}
	if got := d.ccDecoderOpts.SampleRateHz; got != ctrlRate {
		t.Errorf("control decoder built for %v S/s, want the control SDR's own %d", got, ctrlRate)
	}
	if d.controlSampleRate != ctrlRate {
		t.Errorf("control reacquire rate %d S/s, want %d", d.controlSampleRate, ctrlRate)
	}

	if len(d.widebandT2) != 1 {
		t.Fatalf("wideband engines = %d, want 1 (a voice-only device still streams its dongle)", len(d.widebandT2))
	}
	if got := d.widebandT2[0].SampleRateHz(); got != wbRate {
		t.Errorf("wideband engine built for %d S/s, want the device's own %d", got, wbRate)
	}
	if got := len(d.virtualVoiceTuners); got != 3 {
		t.Fatalf("virtual voice taps = %d, want 3", got)
	}
	for _, f := range []uint32{edgeHz, lowHz} {
		if free := d.voicePool.FindFreeForFrequency(f); free == nil {
			t.Errorf("FindFreeForFrequency(%d) = nil: the voice taps' window is not the 10 MS/s device's", f)
		}
	}

	rates := map[string]uint32{}
	for _, st := range d.pool.Snapshot() {
		rates[st.Serial] = st.SampleRateHz
	}
	if rates["mock-00"] != ctrlRate || rates["mock-01"] != wbRate {
		t.Errorf("device status sample_rate_hz = %v, want mock-00 %d and mock-01 %d", rates, ctrlRate, wbRate)
	}
}

// TestBasebandRecorderKeepsDeviceOwnSampleRate: wrapping a device in a
// baseband recorder re-programs its rate through the recorder. It used to
// program the shared sdr.sample_rate, silently replacing a per-device
// sample_rate (#1260, #1411) on any SDR that was also being recorded — the
// hardware then streamed 2.4 MS/s while every consumer was built for 10.
func TestBasebandRecorderKeepsDeviceOwnSampleRate(t *testing.T) {
	const serial = "wb-rec1411"
	const shared, own = 2_400_000, 10_000_000
	dev := newStreamingFake(serial)
	sdr.Register(&fakeWidebandDriver{dev: dev})
	log := slog.New(slog.DiscardHandler)

	d := &Daemon{pool: sdr.NewPool(log)}
	if err := d.pool.OpenWith(sdr.PoolOpenOptions{
		SampleRateHz: shared,
		Hints:        []sdr.Hint{{Serial: serial, Role: sdr.RoleWideband, SampleRateHz: own}},
		Strict:       true,
	}); err != nil {
		t.Fatalf("pool open: %v", err)
	}
	if got := dev.rate.Load(); got != own {
		t.Fatalf("pool programmed %d S/s, want the device's own %d", got, own)
	}
	cfg := config.Config{}
	cfg.SDR.SampleRate = shared
	cfg.Baseband.Record = []config.BasebandRecordConfig{{Serial: serial, Dir: t.TempDir()}}
	d.wrapBasebandRecorders(cfg, log)
	if got := dev.rate.Load(); got != own {
		t.Errorf("after the baseband recorder wrap the device runs at %d S/s, want its own %d", got, own)
	}
}
