package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestValidateESPSDR: each sdr.esp_sdr field is checked, and a board's serial
// may be neither an sdr.devices entry nor a decoder's SDR (a decoder cannot use
// IQ that arrives in bursts).
func TestValidateESPSDR(t *testing.T) {
	board := func(mod func(*ESPSDRConfig)) Config {
		c := Default()
		b := ESPSDRConfig{Port: "/dev/ttyACM0"}
		if mod != nil {
			mod(&b)
		}
		c.SDR.ESPSDR = []ESPSDRConfig{b}
		return c
	}
	cases := []struct {
		name string
		cfg  Config
		want string // "" = valid
	}{
		{"minimal", board(nil), ""},
		{"every field", board(func(b *ESPSDRConfig) {
			b.Serial, b.Baud, b.Reset, b.SampleRate = "esp-1", 1_000_000, "bridge", 40_000_000
			b.CenterFreqHz, b.Gain, b.PPM, b.BandwidthMHz, b.Spectrum = 5_805_000_000, "200", -12.35, 20, "bursts"
		}), ""},
		{"a stream rate", board(func(b *ESPSDRConfig) { b.SampleRate = 125_000 }), ""},
		{"ppm out of range", board(func(b *ESPSDRConfig) { b.PPM = 250 }), "ppm must be within"},
		{"no port", board(func(b *ESPSDRConfig) { b.Port = " " }), "port is required"},
		{"bad reset", board(func(b *ESPSDRConfig) { b.Reset = "toggle" }), "reset must be"},
		{"negative baud", board(func(b *ESPSDRConfig) { b.Baud = -1 }), "baud"},
		{"rate no chip has", board(func(b *ESPSDRConfig) { b.SampleRate = 2_400_000 }), "not a rate the firmware has"},
		{"below the firmware's range", board(func(b *ESPSDRConfig) { b.CenterFreqHz = 99_000_000 }), "center_freq_hz"},
		{"above the firmware's range", board(func(b *ESPSDRConfig) { b.CenterFreqHz = 6_001_000_000 }), "center_freq_hz"},
		{"negative bandwidth", board(func(b *ESPSDRConfig) { b.BandwidthMHz = -1 }), "bandwidth_mhz"},
		{"bad spectrum", board(func(b *ESPSDRConfig) { b.Spectrum = "chip" }), "spectrum must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("Validate: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("Validate = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestValidateESPSDRSerialCollisions(t *testing.T) {
	t.Run("an sdr.devices entry", func(t *testing.T) {
		c := Default()
		c.SDR.Devices = []DeviceConfig{{Serial: "espsdr:ttyACM0", Role: "voice"}}
		c.SDR.ESPSDR = []ESPSDRConfig{{Port: "/dev/ttyACM0"}}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "reserved for the live views") {
			t.Fatalf("Validate = %v, want the shared serial refused", err)
		}
	})
	t.Run("two boards on one serial", func(t *testing.T) {
		c := Default()
		c.SDR.ESPSDR = []ESPSDRConfig{{Port: "/dev/ttyACM0"}, {Port: "/dev/serial/by-id/ttyACM0"}}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "espsdr:ttyACM0") {
			t.Fatalf("Validate = %v, want the derived serial named as a duplicate", err)
		}
	})
	t.Run("a decoder's SDR", func(t *testing.T) {
		c := Default()
		c.SDR.ESPSDR = []ESPSDRConfig{{Port: "/dev/ttyACM0", Serial: "esp-1"}}
		c.APRS.Channels = []APRSChannelConfig{{Serial: "esp-1", FrequencyHz: 144_390_000}}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "no decoder can use") {
			t.Fatalf("Validate = %v, want the decoder's use of the board refused", err)
		}
	})
	t.Run("a decoder's SDR streaming", func(t *testing.T) {
		c := Default()
		c.SDR.ESPSDR = []ESPSDRConfig{{Port: "/dev/ttyACM0", Serial: "esp-1", SampleRate: 250_000}}
		c.M17.Channels = []M17ChannelConfig{{Serial: "esp-1", FrequencyHz: 2_400_500_000}}
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate = %v: a board at a stream rate may serve a decoder", err)
		}
	})
}

// TestESPSDRFractionalPPMFromYAML: ppm takes a fraction.
func TestESPSDRFractionalPPMFromYAML(t *testing.T) {
	var c Config
	if err := yaml.Unmarshal([]byte("sdr:\n  esp_sdr:\n    - port: /dev/ttyACM0\n      ppm: -1.07\n      sample_rate: 250000\n"), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.SDR.ESPSDR) != 1 || c.SDR.ESPSDR[0].PPM != -1.07 || c.SDR.ESPSDR[0].SampleRate != 250_000 {
		t.Fatalf("parsed %+v", c.SDR.ESPSDR)
	}
}

// TestESPSDRSerial: the derived serial is the driver's: "espsdr:" and the
// port's last element, from a Unix path, a Windows COM name or a path with
// backslashes.
func TestESPSDRSerial(t *testing.T) {
	for _, tc := range []struct {
		b    ESPSDRConfig
		want string
	}{
		{ESPSDRConfig{Port: "/dev/ttyACM0"}, "espsdr:ttyACM0"},
		{ESPSDRConfig{Port: "/dev/cu.usbmodem1101"}, "espsdr:cu.usbmodem1101"},
		{ESPSDRConfig{Port: "COM5"}, "espsdr:COM5"},
		{ESPSDRConfig{Port: `\\.\COM12`}, "espsdr:COM12"},
		{ESPSDRConfig{Port: "/dev/ttyACM0", Serial: "bench"}, "bench"},
	} {
		if got := ESPSDRSerial(tc.b); got != tc.want {
			t.Errorf("ESPSDRSerial(%+v) = %q, want %q", tc.b, got, tc.want)
		}
	}
}
