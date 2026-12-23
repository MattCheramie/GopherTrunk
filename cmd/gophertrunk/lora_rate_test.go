package main

import (
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// TestLoRaReceiverFollowsItsSDRsOwnRate: an SDR a lora.channels entry pins
// may run its own sample_rate (#1316), and the receiver's tuner bank must
// be built for the rate that SDR streams at. It was built for the shared
// sdr.sample_rate, which puts every sub-channel tap at the wrong offset and
// the demodulators at the wrong chip rate: nothing decodes, with no
// warning. The same paging defect was fixed in #1316; LoRa kept it.
func TestLoRaReceiverFollowsItsSDRsOwnRate(t *testing.T) {
	const serial = "lora-own-rate"
	registerSDRDriverForTest(t, &fixedSDRDriver{name: "fake-lora-own-rate", serials: []string{serial}})

	cfg := config.Default()
	cfg.API.HTTPAddr = ""
	cfg.Trunking.Systems = nil
	cfg.SDR.SampleRate = 2_400_000
	cfg.SDR.Devices = []config.DeviceConfig{{Serial: serial, Role: "dedicated", SampleRate: 1_000_000}}
	cfg.LoRa.Channels = []config.LoRaChannelConfig{{
		Serial:      serial,
		CenterHz:    868_300_000,
		Bandwidth:   125_000,
		SubChannels: []config.LoRaSubChannelConfig{{OffsetHz: 0}, {OffsetHz: 200_000}},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}

	d, err := NewDaemon(cfg, "lora-rate-test", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	if d.pool == nil {
		t.Fatalf("pool did not open: %v", d.StartupWarnings())
	}
	if e := d.pool.FindBySerial(serial); e == nil || e.Role != sdr.RoleDedicated {
		t.Fatalf("LoRa SDR entry = %+v, want role dedicated", e)
	}
	if len(d.loraReceivers) != 1 || d.loraReceivers[0] == nil {
		t.Fatalf("LoRa receivers = %v; warnings=%v", d.loraReceivers, d.StartupWarnings())
	}
	if got := d.loraReceivers[0].InputRateHz(); got != 1_000_000 {
		t.Fatalf("LoRa receiver built for %d S/s, want the SDR's own 1000000 (sdr.sample_rate is 2400000)", got)
	}
	if got := d.iqBrokers[serial].SampleRateHz(); got != 1_000_000 {
		t.Fatalf("broker rate = %d S/s, want 1000000", got)
	}
}
