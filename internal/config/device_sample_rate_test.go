package config

import (
	"strings"
	"testing"
)

// sdr.devices[].sample_rate (issue #1260, #1411) is accepted only where every
// consumer honours it: a role: voice SDR that a scan-list channel names with
// `device:` (one the conventional scanner owns outright), a role: control SDR,
// or a standalone role: wideband SDR. Anywhere else a mismatched rate would
// decode nothing, so it must be rejected loudly.
func TestValidateDeviceSampleRate(t *testing.T) {
	base := func() Config {
		c := Config{}
		c.SDR.SampleRate = 2_400_000
		c.SDR.Devices = []DeviceConfig{
			{Serial: "CTRL", Role: "control"},
			{Serial: "RTL", Role: "voice"},
			{Serial: "HF", Role: "voice", SampleRate: 912_000},
		}
		c.Scanner.Conventional = []ConvChannelConfig{
			{Label: "Air", FrequencyHz: 126_400_000, Mode: "am", Device: "HF"},
			{Label: "Fire", FrequencyHz: 154_310_000, Mode: "fm"},
		}
		return c
	}
	check := func(name string, c Config, idx int, want string) {
		t.Helper()
		err := validateDeviceSampleRate(idx, c.SDR.Devices[idx], c)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", name, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: error = %v, want one containing %q", name, err, want)
		}
	}

	check("dedicated scanner SDR", base(), 2, "")
	check("no override", base(), 1, "")

	c := base()
	c.Scanner.Conventional[0].Device = ""
	check("voice SDR no channel names", c, 2, "needs a scanner.conventional channel")

	c = base()
	c.SDR.Devices[0].SampleRate = 1_200_000
	check("control SDR", c, 0, "")

	c = base()
	c.SDR.Devices = append(c.SDR.Devices, DeviceConfig{Serial: "WB", Role: "wideband", SampleRate: 10_000_000})
	check("wideband SDR", c, len(c.SDR.Devices)-1, "")

	c = base()
	c.SDR.Devices = append(c.SDR.Devices, DeviceConfig{Serial: "WB", Role: "wideband", Group: "g", SampleRate: 10_000_000})
	check("sdr.groups member", c, len(c.SDR.Devices)-1, "sdr.groups member")

	c = base()
	c.SDR.Devices = append(c.SDR.Devices, DeviceConfig{Serial: "A", Role: "auto", SampleRate: 1_200_000})
	check("auto SDR", c, len(c.SDR.Devices)-1, `role "auto" shares sdr.sample_rate`)

	c = base()
	c.SDR.InputSampleRate = 4_800_000
	check("with input_sample_rate", c, 2, "sdr.input_sample_rate")

	c = base()
	c.SDR.Devices[2].SampleRate = 100_000
	check("below the floor", c, 2, "outside 200 kHz..20 MHz")

	// The whole SDR section reports it too, and dc_avoid_offset_hz is
	// bounded by the device's own rate, not the shared one.
	c = base()
	c.SDR.Devices[2].DCAvoidOffsetHz = 500_000 // < 2.4 MS/s / 2, but ≥ 912 kS/s / 2
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "dc_avoid_offset_hz (500000) must be < sample_rate/2 (456000)") {
		t.Errorf("dc_avoid_offset_hz was not bounded by the device's own sample_rate: %v", err)
	}
}

// #1411: a wideband device's channel plan is checked against the window it
// actually streams — its own sample_rate — not the shared sdr.sample_rate.
// A 10 MS/s Airspy R2 beside a 2.5 MS/s control SDR covers 851-859.5 MHz.
func TestWidebandPlanUsesDeviceSampleRate(t *testing.T) {
	c := Config{}
	c.SDR.SampleRate = 2_400_000
	c.Trunking.Systems = []SystemConfig{{Name: "S", Protocol: "p25", ControlChannels: []uint32{859_487_500}}}
	c.SDR.Devices = []DeviceConfig{{
		Serial: "WB", Role: "wideband", CenterFreqHz: 855_368_750, SampleRate: 10_000_000,
		Channels: []DeviceChannelConfig{{FrequencyHz: 859_487_500, System: "S"}},
	}}
	if err := c.Validate(); err != nil {
		t.Fatalf("10 MS/s device rejected a channel 4.1 MHz off centre: %v", err)
	}
	c.SDR.Devices[0].SampleRate = 0 // the shared 2.4 MS/s window cannot hold it
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "sdr.devices[0].channels[0]") {
		t.Errorf("2.4 MS/s window accepted a channel 4.1 MHz off centre: %v", err)
	}
}

// #1411: a standalone wideband device may be voice-only (voice_taps, no
// fixed channels) when a separate control SDR supplies the grants; with
// neither channels nor voice_taps it would do nothing and stays an error.
func TestWidebandVoiceOnlyDevice(t *testing.T) {
	d := DeviceConfig{Serial: "WB", Role: "wideband", CenterFreqHz: 855_368_750, VoiceTaps: 3}
	if err := validateWidebandDevice(0, d, 10_000_000, nil); err != nil {
		t.Fatalf("voice-only wideband rejected: %v", err)
	}
	d.VoiceTaps = 0
	if err := validateWidebandDevice(0, d, 10_000_000, nil); err == nil {
		t.Fatal("wideband with no channels and no voice_taps accepted")
	}
}
