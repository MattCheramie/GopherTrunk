package config

import (
	"strings"
	"testing"
)

// control_hunt (#1412): one retunable control tap on a wideband device.
func TestValidateControlHunt(t *testing.T) {
	base := func() Config {
		c := Config{}
		c.SDR.SampleRate = 10_000_000
		c.Trunking.Systems = []SystemConfig{{Name: "Spotsy", Protocol: "p25",
			ControlChannels: []uint32{851_250_000, 856_137_500, 859_487_500}}}
		c.SDR.Devices = []DeviceConfig{{Serial: "WB", Role: "wideband",
			CenterFreqHz: 855_368_750, VoiceTaps: 3, ControlHunt: true}}
		return c
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("valid control_hunt rejected: %v", err)
	}
	cases := []struct {
		name string
		mod  func(*Config)
		want string
	}{
		{"candidate outside the window", func(c *Config) { c.SDR.SampleRate = 2_400_000 }, "outside this device's usable"},
		{"polyphase", func(c *Config) { c.SDR.Devices[0].TunerStrategy = "polyphase" }, "not polyphase"},
		{"not P25", func(c *Config) { c.Trunking.Systems[0].Protocol = "dmr" }, "supports P25 Phase 1 / Phase 2"},
		{"two systems, none named", func(c *Config) {
			c.Trunking.Systems = append(c.Trunking.Systems, SystemConfig{Name: "Other", Protocol: "p25", ControlChannels: []uint32{855_000_000}})
		}, "needs control_system"},
		{"unknown system", func(c *Config) { c.SDR.Devices[0].ControlSystem = "Nope" }, `control_system "Nope" is not declared`},
		{"fixed tap for the hunted system", func(c *Config) {
			c.SDR.Devices[0].Channels = []DeviceChannelConfig{{FrequencyHz: 856_137_500, System: "Spotsy"}}
		}, "is hunted by control_hunt"},
		{"negative dwell", func(c *Config) { c.SDR.Devices[0].ControlDwellMs = -1 }, "control_dwell_ms must be >= 0"},
		{"dwell without the hunt", func(c *Config) {
			c.SDR.Devices[0].ControlHunt = false
			c.SDR.Devices[0].ControlDwellMs = 3000
		}, "need control_hunt: true"},
		{"on a control SDR", func(c *Config) {
			c.SDR.Devices = append(c.SDR.Devices, DeviceConfig{Serial: "CTRL", Role: "control", ControlHunt: true})
		}, "apply only to role: wideband"},
	}
	for _, tc := range cases {
		c := base()
		tc.mod(&c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one containing %q", tc.name, err, tc.want)
		}
	}
	// Named among several systems is fine; so is a 2nd system on a fixed tap.
	c := base()
	c.Trunking.Systems = append(c.Trunking.Systems, SystemConfig{Name: "Other", Protocol: "p25", ControlChannels: []uint32{855_000_000}})
	c.SDR.Devices[0].ControlSystem = "Spotsy"
	c.SDR.Devices[0].Channels = []DeviceChannelConfig{{FrequencyHz: 855_000_000, System: "Other"}}
	if err := c.Validate(); err != nil {
		t.Errorf("named hunt beside another system's fixed tap rejected: %v", err)
	}
}
