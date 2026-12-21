package main

import (
	"context"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// TestDaemonOpensAnS31OnTheNetwork: an sdr.esp_sdr entry with a host opens
// the board over Ethernet, dedicated, under the serial config derives (the
// one the start-up tune looks its broker up by), and is tuned to
// center_freq_hz through that broker. A single-channel decoder that names
// it receives continuous IQ at the configured rate.
func TestDaemonOpensAnS31OnTheNetwork(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	entry := config.ESPSDRConfig{Host: b.Host, SampleRate: 4_000_000, CenterFreqHz: 2_412_000_000, PPM: -1.5}
	cfg := espSDRDaemonConfig(entry)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	serial := config.ESPSDRSerial(entry)
	infos, _ := espsdr.New([]espsdr.Spec{{Host: b.Host}}, quietLog()).Enumerate()
	if len(infos) != 1 || infos[0].Serial != serial {
		t.Fatalf("config serial %q, driver lists %+v: the start-up tune would miss the board", serial, infos)
	}

	d, err := NewDaemon(cfg, "espsdr-s31-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	if d.pool == nil {
		t.Fatal("no SDR pool: the board did not open")
	}
	e := d.pool.FindBySerial(serial)
	if e == nil {
		t.Fatalf("no pool entry for %s; entries %v", serial, d.pool.Entries())
	}
	if e.Role != sdr.RoleDedicated {
		t.Errorf("role %v, want dedicated", e.Role)
	}
	if _, burst := sdr.IsBurstDevice(e.Device); burst {
		t.Error("an S31 reports bursts")
	}
	br := d.iqBrokers[serial]
	if br == nil {
		t.Fatal("no IQ broker for the board")
	}
	if got := br.CenterFreqHz(); got != 2_412_000_000 {
		t.Errorf("broker centre %d, want center_freq_hz 2412000000", got)
	}
	rate := d.decoderSDRRate(cfg, serial)
	if rate != 4_000_000 {
		t.Fatalf("decoder rate %d, want 4 MS/s", rate)
	}

	c := &counter{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.runSingleChannelDecoder(ctx, "m17", serial, 2_412_300_000, newSingleChannelFrontEnd(rate), c.decode)
	}()
	eventually(t, "IQ to reach the decoder", func() bool { return c.chunks.Load() > 10 })
	_, boardRate, _, _, transport := b.Settings()
	cancel()
	<-done
	if boardRate != 16_000_000 || transport != "ethernet" {
		t.Errorf("the board streamed at %d over %q, want 16 MS/s (filtered down to 4) over ethernet", boardRate, transport)
	}
	eventually(t, "the board to stop when the decoder stops", func() bool {
		_, _, _, _, tr := b.Settings()
		return tr == "idle"
	})
}

// TestDaemonS31KeepsItsOwnRate: with no sample_rate a board keeps the rate
// it is set to, and one at 40 MS/s, beyond GopherTrunk's 20 MS/s, joins at
// 20.
func TestDaemonS31KeepsItsOwnRate(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	b40 := espsdrtest.NewS31Board(t)
	setS31Rate(t, b40, 40_000_000)

	for _, tc := range []struct {
		b    *espsdrtest.S31Board
		want uint32
	}{{b, 16_000_000}, {b40, 20_000_000}} {
		entry := config.ESPSDRConfig{Host: tc.b.Host, Serial: "esp-s31"}
		cfg := espSDRDaemonConfig(entry)
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
		d, err := NewDaemon(cfg, "espsdr-s31-daemon-test", quietLog())
		if err != nil {
			t.Fatalf("NewDaemon: %v", err)
		}
		e := d.pool.FindBySerial("esp-s31")
		if e == nil {
			d.Close()
			t.Fatal("no pool entry for esp-s31")
		}
		if got := e.SampleRateHz(cfg.SDR.SampleRate); got != tc.want {
			t.Errorf("board at its own rate: entry rate %d, want %d", got, tc.want)
		}
		d.Close()
	}
}

// setS31Rate sets the fake board's rate as another program would, before
// GopherTrunk opens it.
func setS31Rate(t *testing.T, b *espsdrtest.S31Board, rate uint32) {
	t.Helper()
	b.ChangeByOther(map[string]uint32{"rate": rate})
	if _, got, _, _, _ := b.Settings(); got != rate {
		t.Fatalf("fake board at %d, want %d", got, rate)
	}
}
