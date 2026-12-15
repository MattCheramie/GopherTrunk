package main

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
)

// The virtual voice and signalling taps of a wideband SDR read the engine's
// overlap-save bank only when that engine was built with it: strategy ols
// (whose rates fit); never ddc, polyphase or auto.
func TestWidebandSharedTapsWiredOnlyForOverlapSave(t *testing.T) {
	for _, tc := range []struct {
		strategy string
		rate     uint32
		want     bool
	}{
		{"ols", 2_400_000, true},
		{"ols", 2_400_200, false}, // does not divide into blocks: engine falls back to DDC
		{"ddc", 2_400_000, false},
		{"polyphase", 2_400_000, false},
		{"", 2_400_000, false},
		{"auto", 2_400_000, false},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.strategy, tc.rate), func(t *testing.T) {
			registerMockDongle(t)
			cfg := config.Default()
			cfg.SDR.SampleRate = tc.rate
			cfg.SDR.Devices = []config.DeviceConfig{{
				Serial: "mock-00", Role: "wideband", CenterFreqHz: 467_900_000,
				TunerStrategy: tc.strategy, VoiceTaps: 2, SignallingTaps: 1,
				Channels: []config.DeviceChannelConfig{{FrequencyHz: 467_912_500, System: "Fire"}},
			}}
			cfg.API.HTTPAddr = ""
			cfg.Trunking.Systems = []config.SystemConfig{{Name: "Fire", Protocol: "dmr-tier2", ControlChannels: []uint32{467_912_500}}}
			cfg.Storage.Path = ""
			cfg.Storage.CCCacheFile = ""
			cfg.Recordings.Dir = ""
			d, err := NewDaemon(cfg, "test-shared-taps", slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatalf("NewDaemon: %v", err)
			}
			if len(d.widebandT2) != 1 {
				t.Fatalf("%d wideband engines, want 1", len(d.widebandT2))
			}
			if got := d.widebandT2[0].SharedTapsAvailable(); got != tc.want {
				t.Fatalf("engine SharedTapsAvailable = %v, want %v", got, tc.want)
			}
			taps := d.wbTapsBySerial[d.widebandT2[0].Serial()]
			if len(taps) != 3 {
				t.Fatalf("%d virtual taps indexed for the SDR, want 3 (2 voice + 1 signalling)", len(taps))
			}
			warned := false
			for _, w := range d.startupWarnings {
				if strings.Contains(w, "tuner_strategy ols does not fit") {
					warned = true
				}
			}
			if wantWarn := tc.strategy == "ols" && !tc.want; warned != wantWarn {
				t.Errorf("ols fallback startup warning = %v, want %v (warnings %q)", warned, wantWarn, d.startupWarnings)
			}
			for _, vt := range taps {
				if vt.UsesSharedTaps() != tc.want {
					t.Errorf("%s: UsesSharedTaps = %v, want %v", vt.Serial(), vt.UsesSharedTaps(), tc.want)
				}
				if tc.want && vt.SampleRateExactHz() != 48000 {
					t.Errorf("%s: rate %.3f, want the shared tap's 48000", vt.Serial(), vt.SampleRateExactHz())
				}
			}
		})
	}
}
