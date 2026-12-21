package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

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

// TestDaemonDecodesFromAStreamingESPSDRBoard: an ESP32-S3 with a stream
// rate in sdr.esp_sdr opens streaming, and a single-channel decoder on it
// receives continuous IQ at that rate through the board's broker.
func TestDaemonDecodesFromAStreamingESPSDRBoard(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz, b.ToneAmp = 2_400_510_000, 0.3
	useFakeESPSDR(t, b)
	cfg := espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", Serial: "esp-s3", SampleRate: 250_000, PPM: 1.25})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	d, err := NewDaemon(cfg, "espsdr-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	e := d.pool.FindBySerial("esp-s3")
	if e == nil {
		t.Fatal("no pool entry for esp-s3")
	}
	if n, burst := sdr.IsBurstDevice(e.Device); burst {
		t.Fatalf("the board delivers bursts of %d at sample_rate 250000", n)
	}
	rate := d.decoderSDRRate(cfg, "esp-s3")
	if rate != 250_000 {
		t.Fatalf("decoder rate %d, want 250000", rate)
	}
	c := &counter{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.runSingleChannelDecoder(ctx, "m17", "esp-s3", 2_400_500_000, newSingleChannelFrontEnd(rate), c.decode)
	}()
	eventually(t, "IQ to reach the decoder", func() bool { return c.chunks.Load() > 10 })
	cancel()
	<-done
	// 2400.5 MHz at 1.25 ppm: the LO 4 MHz below, corrected for the
	// crystal (2396.497 MHz), in whole MHz and kilohertz.
	cmds := b.Commands()
	for _, want := range []string{"FOFS 497", "FREQ 2396", "IQS 0 64 8 6 7 2"} {
		if !slices.Contains(cmds, want) {
			t.Errorf("no %q in %q", want, cmds)
		}
	}
}

// TestDaemonRefusesADecoderOnABurstBoard: a board that delivers bursts
// starts no decoder (it would decode across the gaps), and a chip without
// the stream that is set to a stream rate is left out of the pool.
func TestDaemonRefusesADecoderOnABurstBoard(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Info = "C6SDR 6 burst 16380"
	useFakeESPSDR(t, b)
	d, err := NewDaemon(espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", Serial: "esp-c6"}), "espsdr-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	c := &counter{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.runSingleChannelDecoder(ctx, "m17", "esp-c6", 2_400_500_000, nil, c.decode); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil || c.passes.Load() != 0 {
		t.Fatalf("the decoder ran %d passes on a burst board", c.passes.Load())
	}
	for _, cmd := range b.Commands() {
		if strings.HasPrefix(cmd, "CAP16") || strings.HasPrefix(cmd, "CAP20") || strings.HasPrefix(cmd, "IQS ") {
			t.Errorf("the board was asked for IQ: %q", cmd)
		}
	}

	d2, err := NewDaemon(espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", Serial: "esp-c6", SampleRate: 250_000}), "espsdr-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d2.Close)
	if d2.pool != nil && d2.pool.FindBySerial("esp-c6") != nil {
		t.Error("a C6 at a stream rate joined the pool")
	}
}
