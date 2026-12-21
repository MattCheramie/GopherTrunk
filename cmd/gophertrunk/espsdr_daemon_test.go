package main

import (
	"slices"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// espSDRDaemonConfig is a daemon config whose only radio is one ESP-SDR
// board, with nothing that would decode.
func espSDRDaemonConfig(entry config.ESPSDRConfig) config.Config {
	cfg := config.Default()
	cfg.API.HTTPAddr = ""
	cfg.SDR.Devices = nil
	cfg.Trunking.Systems = nil
	cfg.SDR.ESPSDR = []config.ESPSDRConfig{entry}
	return cfg
}

// TestDaemonOpensAnESPSDRBoardDedicated: the board joins the pool reserved,
// at its own rate (no chip has sdr.sample_rate's 2.4 MS/s), and is tuned to
// center_freq_hz at start-up through its broker, which reads the frequency
// back. No decoder may take it, and the input decimator must not wrap it.
func TestDaemonOpensAnESPSDRBoardDedicated(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	cfg := espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", CenterFreqHz: 2_440_000_000})
	cfg.SDR.InputSampleRate = 2 * cfg.SDR.SampleRate // would wrap any other device

	d, err := NewDaemon(cfg, "espsdr-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	if d.pool == nil {
		t.Fatal("no SDR pool: the board did not open")
	}
	e := d.pool.FindBySerial("espsdr:ttyFAKE0")
	if e == nil {
		t.Fatalf("no pool entry for espsdr:ttyFAKE0; entries %v", d.pool.Entries())
	}
	if e.Role != sdr.RoleDedicated {
		t.Errorf("role %v, want dedicated: a board that delivers bursts must not be a control or voice SDR", e.Role)
	}
	if got := e.SampleRateHz(cfg.SDR.SampleRate); got != 16_000_000 {
		t.Errorf("entry rate %d, want the board's own 16 MS/s", got)
	}
	if _, ok := sdr.IsBurstDevice(e.Device); !ok {
		t.Errorf("%T is not a burst device: the input decimator (or another wrapper) hid it", e.Device)
	}
	br := d.iqBrokers["espsdr:ttyFAKE0"]
	if br == nil {
		t.Fatal("no IQ broker for the board")
	}
	if got := br.CenterFreqHz(); got != 2_440_000_000 {
		t.Errorf("broker centre %d, want center_freq_hz 2440000000", got)
	}
	if got := br.SampleRateHz(); got != 16_000_000 {
		t.Errorf("broker rate %d, want 16 MS/s", got)
	}
	if !slices.Contains(b.Commands(), "FREQ 2440") {
		t.Errorf("the board was never tuned to 2440 MHz; commands %q", b.Commands())
	}
}

// TestDaemonTunesAnESPSDRBoardAbove32Bits: a C5's 5 GHz centre, which a
// uint32 frequency cannot hold, reaches the board and the broker.
func TestDaemonTunesAnESPSDRBoardAbove32Bits(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	cfg := espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", CenterFreqHz: 5_805_000_000})

	d, err := NewDaemon(cfg, "espsdr-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	br := d.iqBrokers["espsdr:ttyFAKE0"]
	if br == nil {
		t.Fatal("no IQ broker for the board")
	}
	if got := br.CenterFreqHz(); got != 5_805_000_000 {
		t.Errorf("broker centre %d, want 5805000000", got)
	}
	if !slices.Contains(b.Commands(), "FREQ 5805") {
		t.Errorf("the board was never tuned to 5805 MHz; commands %q", b.Commands())
	}
}

// TestDaemonESPSDRGainAndRate: a configured rate and gain index reach the
// board; an empty gain leaves the board's own (a chip with no hardware AGC
// would refuse "auto").
func TestDaemonESPSDRGainAndRate(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	cfg := espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", SampleRate: 40_000_000, Gain: "200"})

	d, err := NewDaemon(cfg, "espsdr-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	e := d.pool.FindBySerial("espsdr:ttyFAKE0")
	if e == nil {
		t.Fatal("no pool entry for the board")
	}
	if got := e.SampleRateHz(cfg.SDR.SampleRate); got != 40_000_000 {
		t.Errorf("rate %d, want sample_rate 40 MS/s", got)
	}
	if !slices.Contains(b.Commands(), "GAIN MANUAL 20") {
		t.Errorf("gain index 20 never reached the board; commands %q", b.Commands())
	}

	b2 := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b2)
	d2, err := NewDaemon(espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE1"}), "espsdr-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d2.Close)
	for _, c := range b2.Commands() {
		if c == "GAIN HARDWARE" || len(c) > 11 && c[:11] == "GAIN MANUAL" {
			t.Errorf("an empty gain sent %q; it should leave the board's own", c)
		}
	}
}
