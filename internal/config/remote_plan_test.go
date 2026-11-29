package config

import (
	"strings"
	"testing"
)

// #1404: an sdr.devices entry whose serial matches a network source is that
// radio's plan. This is the reporter's LimeSDR-over-SoapyRemote config, which
// they could only run by adding a trailing space to the devices serial.
func TestRemotePlanLimeWideband(t *testing.T) {
	c := Config{}
	c.SDR.SampleRate = 3_200_000
	c.Trunking.Systems = []SystemConfig{{Name: "King George County", Protocol: "p25",
		ControlChannels: []uint32{769_606_250, 770_806_250, 771_206_250, 771_506_250}}}
	c.SDR.SoapyRemote = []SoapyRemoteConfig{{Addr: "127.0.0.1:55132", Driver: "lime", Serial: "lime-mini",
		Format: "CS16", Gain: "450", Antennas: []string{"LNAW"}}}
	var chans []DeviceChannelConfig
	for _, f := range c.Trunking.Systems[0].ControlChannels {
		chans = append(chans, DeviceChannelConfig{FrequencyHz: f, System: "King George County"})
	}
	c.SDR.Devices = []DeviceConfig{{Serial: "lime-mini", Role: "wideband", CenterFreqHz: 770_781_250,
		VoiceTaps: 2, TunerStrategy: "ddc", Channels: chans}}
	if err := c.Validate(); err != nil {
		t.Fatalf("Lime wideband plan rejected: %v", err)
	}
	r, ok := c.RemotePlan(c.SDR.Devices[0])
	if !ok || r.Path != "sdr.soapy_remote[0]" {
		t.Errorf("RemotePlan = %+v, %v; want sdr.soapy_remote[0]", r, ok)
	}
	if n := c.LocalDeviceCount(); n != 0 {
		t.Errorf("LocalDeviceCount = %d, want 0: a plan is not a USB hint", n)
	}
	// A control plan with dc_avoid — the issue's minimum fix.
	c.SDR.Devices = []DeviceConfig{{Serial: "lime-mini", Role: "control", DCAvoid: true}}
	if err := c.Validate(); err != nil {
		t.Errorf("control plan with dc_avoid rejected: %v", err)
	}
}

func TestRemotePlanRejections(t *testing.T) {
	base := func() Config {
		c := Config{}
		c.SDR.RTLTCP = []RTLTCPConfig{{Addr: "h:1234", Serial: "net"}}
		c.SDR.Devices = []DeviceConfig{{Serial: "net", Role: "voice"}}
		return c
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("plain plan rejected: %v", err)
	}
	cases := []struct {
		name string
		mod  func(*Config)
		want string
	}{
		{"role on both", func(c *Config) { c.SDR.RTLTCP[0].Role = "control" }, "set role on the sdr.devices entry only"},
		{"gains disagree", func(c *Config) { c.SDR.RTLTCP[0].Gain = "300"; c.SDR.Devices[0].Gain = "400" }, "different gains"},
		{"ppm disagree", func(c *Config) { c.SDR.RTLTCP[0].PPM = 3; c.SDR.Devices[0].PPM = 5 }, "different ppm"},
		{"USB-only key", func(c *Config) { c.SDR.Devices[0].BlogV4 = true }, "USB driver settings"},
		{"two network sources, one serial", func(c *Config) {
			c.SDR.SoapyRemote = []SoapyRemoteConfig{{Addr: "h:55132", Serial: "net"}}
		}, `sdr.soapy_remote[0]: serial "net" collides with sdr.rtl_tcp[0]`},
		{"wideband on the network entry", func(c *Config) {
			c.SDR.Devices = nil
			c.SDR.RTLTCP[0].Role = "wideband"
		}, "add an sdr.devices entry with the same serial"},
		// The trailing-space bypass is closed: two devices entries that the
		// pool would bind to the same radio collide.
		{"devices duplicate by normalised serial", func(c *Config) {
			c.SDR.Devices = append(c.SDR.Devices, DeviceConfig{Serial: "NET ", Role: "control"})
		}, "duplicate serial"},
	}
	for _, tc := range cases {
		c := base()
		tc.mod(&c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one containing %q", tc.name, err, tc.want)
		}
	}
	// Agreeing settings on both entries are fine.
	c := base()
	c.SDR.RTLTCP[0].Gain, c.SDR.Devices[0].Gain = "300", "300"
	c.SDR.RTLTCP[0].Role = "voice"
	if err := c.Validate(); err != nil {
		t.Errorf("agreeing gain / role rejected: %v", err)
	}
}

func TestSerialKey(t *testing.T) {
	for in, want := range map[string]string{
		"lime-mini ":           "lime-mini",
		"LIME-Mini":            "lime-mini",
		"AIRSPY SN:644064DC2B": "644064dc2b",
		"airspy_sn:644064dc2b": "644064dc2b",
		"":                     "",
	} {
		if got := SerialKey(in); got != want {
			t.Errorf("SerialKey(%q) = %q, want %q", in, got, want)
		}
	}
}
