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
	net := func(mod func(*ESPSDRConfig)) Config {
		return board(func(b *ESPSDRConfig) {
			b.Port, b.Host = "", "192.168.1.50"
			if mod != nil {
				mod(b)
			}
		})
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
		{"board_rate on a serial board", board(func(b *ESPSDRConfig) { b.BoardRate = 40_000_000 }), "board_rate applies"},
		{"gpio", board(func(b *ESPSDRConfig) { b.GPIO = []string{"4=1", "14=z", "5=off,6=high"} }), ""},
		{"gpio without a state", board(func(b *ESPSDRConfig) { b.GPIO = []string{"4"} }), "<pin>=<state>"},
		{"gpio state 2", board(func(b *ESPSDRConfig) { b.GPIO = []string{"4=2"} }), "the state is Z"},
		{"gpio pin 64", board(func(b *ESPSDRConfig) { b.GPIO = []string{"64=1"} }), "0 to 63"},
		{"gpio pin twice", board(func(b *ESPSDRConfig) { b.GPIO = []string{"4=1", "4=0"} }), "set twice"},
		{"dc_correction on a serial board", board(func(b *ESPSDRConfig) { off := false; b.DCCorrection = &off }), "dc_correction applies"},

		// An ESP32-S31 on the network.
		{"host", net(nil), ""},
		{"host, every field", net(func(b *ESPSDRConfig) {
			b.Host, b.Serial, b.SampleRate, b.BoardRate = "http://esp-sdr.local:8080", "s31", 20_000_000, 40_000_000
			b.CenterFreqHz, b.Gain, b.PPM, b.BandwidthMHz = 2_412_000_000, "auto", 1.5, 20
		}), ""},
		{"host at 4 MS/s from 40", net(func(b *ESPSDRConfig) { b.SampleRate, b.BoardRate = 4_000_000, 40_000_000 }), ""},
		{"host and port", net(func(b *ESPSDRConfig) { b.Port = "/dev/ttyACM0" }), "not both"},
		{"host, dc_correction off", net(func(b *ESPSDRConfig) { off := false; b.DCCorrection = &off }), ""},
		{"host, gpio", net(func(b *ESPSDRConfig) { b.GPIO = []string{"4=1"} }), "no GPIO outputs"},
		{"host that is no address", net(func(b *ESPSDRConfig) { b.Host = "esp-sdr.local" }), "http:// and a host name"},
		{"host at 40 MS/s", net(func(b *ESPSDRConfig) { b.SampleRate = 40_000_000 }), "board_rate: 40000000"},
		{"host at a rate it lacks", net(func(b *ESPSDRConfig) { b.SampleRate = 2_400_000 }), "whole fraction of 16000000 or 20000000"},
		{"host at 2 MS/s, filtered from 16", net(func(b *ESPSDRConfig) { b.SampleRate = 2_000_000 }), ""},
		{"host at 2.5 MS/s, filtered from 20", net(func(b *ESPSDRConfig) { b.SampleRate = 2_500_000 }), ""},
		{"host below 1.25 MS/s", net(func(b *ESPSDRConfig) { b.SampleRate = 1_000_000 }), "from 1250000 up"},
		{"host, rate no fraction of board_rate", net(func(b *ESPSDRConfig) { b.SampleRate, b.BoardRate = 6_000_000, 40_000_000 }), "whole fraction"},
		{"host, board_rate it lacks", net(func(b *ESPSDRConfig) { b.BoardRate = 30_000_000 }), "board_rate 30000000"},
		{"host with a baud", net(func(b *ESPSDRConfig) { b.Baud = 115200 }), "baud applies"},
		{"host with a reset", net(func(b *ESPSDRConfig) { b.Reset = "jtag" }), "reset applies"},
		{"host with burst spectra", net(func(b *ESPSDRConfig) { b.Spectrum = "bursts" }), "spectrum applies"},
		{"host outside its tuning", net(func(b *ESPSDRConfig) { b.CenterFreqHz = 2_440_000_000 - 500_000_000 }), "2150-2800 MHz"},
		{"host with a narrow bandwidth", net(func(b *ESPSDRConfig) { b.BandwidthMHz = 10 }), "13-54"},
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
	t.Run("a decoder's SDR on the network", func(t *testing.T) {
		c := Default()
		c.SDR.ESPSDR = []ESPSDRConfig{{Host: "192.168.1.50", Serial: "s31"}}
		c.M17.Channels = []M17ChannelConfig{{Serial: "s31", FrequencyHz: 2_400_500_000}}
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate = %v: an ESP32-S31 streams continuously and may serve a decoder", err)
		}
	})
	t.Run("two entries for one board on the network", func(t *testing.T) {
		c := Default()
		c.SDR.ESPSDR = []ESPSDRConfig{{Host: "192.168.1.50"}, {Host: "http://192.168.1.50/"}}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "espsdr:192.168.1.50") {
			t.Fatalf("Validate = %v, want the derived serial named as a duplicate", err)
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
// backslashes, or "espsdr:" and the host (its port when not 80).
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
		{ESPSDRConfig{Host: "192.168.1.50"}, "espsdr:192.168.1.50"},
		{ESPSDRConfig{Host: "192.168.1.50:80"}, "espsdr:192.168.1.50"},
		{ESPSDRConfig{Host: "192.168.1.50:8080"}, "espsdr:192.168.1.50-8080"},
		{ESPSDRConfig{Host: "http://esp-sdr.local/"}, "espsdr:esp-sdr.local"},
	} {
		if got := ESPSDRSerial(tc.b); got != tc.want {
			t.Errorf("ESPSDRSerial(%+v) = %q, want %q", tc.b, got, tc.want)
		}
	}
}

// TestESPSDRBoardControlsFromYAML: gpio is a list of pin=state strings,
// dc_correction a boolean that stays unset when absent.
func TestESPSDRBoardControlsFromYAML(t *testing.T) {
	var c Config
	src := "sdr:\n  esp_sdr:\n    - port: /dev/ttyACM0\n      gpio: [\"4=1\", \"14=0\"]\n    - host: 192.168.1.50\n      dc_correction: false\n    - host: 192.168.1.51\n"
	if err := yaml.Unmarshal([]byte(src), &c); err != nil {
		t.Fatal(err)
	}
	b := c.SDR.ESPSDR
	if len(b) != 3 || strings.Join(b[0].GPIO, " ") != "4=1 14=0" || b[1].DCCorrection == nil || *b[1].DCCorrection || b[2].DCCorrection != nil {
		t.Fatalf("parsed %+v", b)
	}
}
