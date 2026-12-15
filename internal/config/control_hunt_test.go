package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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

// control_hunts: one independent hunt per system on the same wideband device.
func TestValidateControlHunts(t *testing.T) {
	base := func() Config {
		c := Config{}
		c.SDR.SampleRate = 10_000_000
		c.Trunking.Systems = []SystemConfig{
			{Name: "A", Protocol: "p25", ControlChannels: []uint32{851_250_000, 852_000_000}},
			{Name: "B", Protocol: "p25", ControlChannels: []uint32{855_000_000, 856_137_500}},
		}
		c.SDR.Devices = []DeviceConfig{{Serial: "WB", Role: "wideband",
			CenterFreqHz: 855_368_750, VoiceTaps: 4,
			ControlHunts: []ControlHuntConfig{{System: "A"}, {System: "B", DwellMs: 2000}}}}
		return c
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("valid control_hunts rejected: %v", err)
	}
	cases := []struct {
		name string
		mod  func(*Config)
		want string
	}{
		{"legacy form beside list", func(c *Config) { c.SDR.Devices[0].ControlHunt = true }, "mutually exclusive"},
		{"duplicate system", func(c *Config) { c.SDR.Devices[0].ControlHunts[1].System = "A" }, "listed more than once"},
		{"empty system", func(c *Config) { c.SDR.Devices[0].ControlHunts[0].System = "" }, "system is required"},
		{"unknown system", func(c *Config) { c.SDR.Devices[0].ControlHunts[0].System = "Nope" }, "is not declared"},
		{"not P25", func(c *Config) { c.Trunking.Systems[0].Protocol = "dmr" }, "supports P25 Phase 1 / Phase 2"},
		{"candidate outside the window", func(c *Config) { c.SDR.SampleRate = 2_400_000 }, "outside this device's usable"},
		{"fixed tap for a hunted system", func(c *Config) {
			c.SDR.Devices[0].Channels = []DeviceChannelConfig{{FrequencyHz: 851_250_000, System: "A"}}
		}, "is hunted by control_hunt/control_hunts"},
		{"negative dwell", func(c *Config) { c.SDR.Devices[0].ControlHunts[0].DwellMs = -1 }, "dwell_ms must be >= 0"},
		{"polyphase", func(c *Config) { c.SDR.Devices[0].TunerStrategy = "polyphase" }, "not polyphase"},
		{"on a control SDR", func(c *Config) {
			c.SDR.Devices = append(c.SDR.Devices, DeviceConfig{Serial: "CTRL", Role: "control",
				ControlHunts: []ControlHuntConfig{{System: "A"}}})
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
}

// TestControlHuntsYAMLDecode pins the YAML shape: control_hunts is a list of
// per-system entries with an optional per-hunt dwell.
func TestControlHuntsYAMLDecode(t *testing.T) {
	const doc = `
sdr:
  sample_rate: 10000000
  devices:
    - serial: WB
      role: wideband
      center_freq_hz: 855368750
      voice_taps: 4
      control_hunts:
        - system: A
        - system: B
          dwell_ms: 2000
trunking:
  systems:
    - name: A
      protocol: p25
      control_channels: [851250000]
    - name: B
      protocol: p25
      control_channels: [855000000]
`
	var c Config
	if err := yaml.Unmarshal([]byte(doc), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.SDR.Devices) != 1 || len(c.SDR.Devices[0].ControlHunts) != 2 {
		t.Fatalf("decoded control_hunts = %+v, want two entries", c.SDR.Devices)
	}
	if got := c.SDR.Devices[0].ControlHunts[1]; got.System != "B" || got.DwellMs != 2000 {
		t.Errorf("second hunt = %+v, want B/2000", got)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("decoded multi-hunt config rejected: %v", err)
	}
}

// A device whose only work is its control hunts is a valid wideband device,
// as one with control_hunt: true is: voice_taps left unset means the daemon
// picks the tap count, and the hunts are what it decodes.
func TestValidateControlHuntsNeedNoChannelsOrVoiceTaps(t *testing.T) {
	c := Config{}
	c.SDR.SampleRate = 10_000_000
	c.Trunking.Systems = []SystemConfig{
		{Name: "A", Protocol: "p25", ControlChannels: []uint32{851_250_000, 852_000_000}},
		{Name: "B", Protocol: "p25", ControlChannels: []uint32{855_000_000, 856_137_500}},
	}
	c.SDR.Devices = []DeviceConfig{{Serial: "WB", Role: "wideband", CenterFreqHz: 855_368_750,
		ControlHunts: []ControlHuntConfig{{System: "A"}, {System: "B"}}}}
	if err := c.Validate(); err != nil {
		t.Errorf("control_hunts with no channels and voice_taps unset rejected: %v", err)
	}
	// The single-hunt form already passes; the two must agree.
	c.SDR.Devices[0].ControlHunts = nil
	c.SDR.Devices[0].ControlHunt = true
	c.SDR.Devices[0].ControlSystem = "A"
	if err := c.Validate(); err != nil {
		t.Errorf("control_hunt with no channels and voice_taps unset rejected: %v", err)
	}
}

// Two taps on one carrier cannot tell whose control channel it is: a P25
// control tap parks on any control channel that decodes, so a frequency two
// hunts share (or a hunt shares with another system's fixed tap) would publish
// one site's grants under two system names.
func TestValidateControlHuntsRejectSharedFrequency(t *testing.T) {
	base := func() Config {
		c := Config{}
		c.SDR.SampleRate = 10_000_000
		c.Trunking.Systems = []SystemConfig{
			{Name: "A", Protocol: "p25", ControlChannels: []uint32{851_250_000, 852_000_000}},
			{Name: "B", Protocol: "p25", ControlChannels: []uint32{855_000_000, 856_137_500}},
			{Name: "C", Protocol: "p25", ControlChannels: []uint32{857_000_000, 856_137_500}},
		}
		c.SDR.Devices = []DeviceConfig{{Serial: "WB", Role: "wideband", CenterFreqHz: 855_368_750, VoiceTaps: 2,
			ControlHunts: []ControlHuntConfig{{System: "A"}, {System: "B"}},
			Channels:     []DeviceChannelConfig{{FrequencyHz: 857_000_000, System: "C"}}}}
		return c
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("two hunts beside a third system's fixed tap rejected: %v", err)
	}
	c := base()
	c.Trunking.Systems[1].ControlChannels[1] = 852_000_000 // B now lists one of A's
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), `852000000 Hz is a control channel of both "A" and "B"`) {
		t.Errorf("two hunts sharing a candidate: err = %v", err)
	}
	c = base()
	c.SDR.Devices[0].Channels[0].FrequencyHz = 856_137_500 // C's fixed tap on one of B's candidates
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), `856137500 Hz is a control_hunts candidate of "B"`) {
		t.Errorf("fixed tap on a hunt candidate: err = %v", err)
	}
}
