package config

import (
	"strings"
	"testing"
)

// tuner_strategy ols is accepted on a wideband device, on a group, and with
// control_hunt / control_hunts; an unknown strategy is still rejected.
func TestValidateTunerStrategyOLS(t *testing.T) {
	dev := func(strategy string) Config {
		return Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000, TunerStrategy: strategy,
				Channels: []DeviceChannelConfig{{FrequencyHz: 453_125_000, System: "x"}},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2"}}},
		}
	}
	if err := dev("ols").Validate(); err != nil {
		t.Errorf("wideband ols rejected: %v", err)
	}
	if err := dev("olsx").Validate(); err == nil || !strings.Contains(err.Error(), "auto|ddc|polyphase|ols") {
		t.Errorf("unknown strategy: err = %v", err)
	}

	hunt := func(list bool) Config {
		c := Config{}
		c.SDR.SampleRate = 10_000_000
		c.Trunking.Systems = []SystemConfig{{Name: "A", Protocol: "p25", ControlChannels: []uint32{851_250_000, 852_000_000}}}
		d := DeviceConfig{Serial: "WB", Role: "wideband", CenterFreqHz: 855_368_750, VoiceTaps: 2, TunerStrategy: "ols"}
		if list {
			d.ControlHunts = []ControlHuntConfig{{System: "A"}}
		} else {
			d.ControlHunt = true
		}
		c.SDR.Devices = []DeviceConfig{d}
		return c
	}
	for _, list := range []bool{false, true} {
		if err := hunt(list).Validate(); err != nil {
			t.Errorf("ols with control hunts (list=%v) rejected: %v", list, err)
		}
	}

	g := SDRGroupConfig{Name: "south", TunerStrategy: "ols",
		Channels: []DeviceChannelConfig{{FrequencyHz: 851_012_500, System: "P25"}, {FrequencyHz: 852_000_000 - 987_500, System: "P25"}}}
	c := groupConfig(g, member("A"), member("B"))
	for _, e := range c.ValidateAll() {
		if strings.Contains(e.Error(), "tuner_strategy") {
			t.Errorf("group ols rejected: %v", e)
		}
	}
	g.TunerStrategy = "magic"
	c = groupConfig(g, member("A"), member("B"))
	found := false
	for _, e := range c.ValidateAll() {
		if strings.Contains(e.Error(), "tuner_strategy must be auto|ddc|polyphase|ols") {
			found = true
		}
	}
	if !found {
		t.Error("group with an unknown strategy not rejected")
	}
}
