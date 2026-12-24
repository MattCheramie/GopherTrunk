package config

import (
	"strings"
	"testing"
)

// TestValidateLoRa: a bandwidth written in kHz, and spreading factors the
// decoder does not handle, are refused with the section path; the 2.4 GHz
// bandwidths, the sub-GHz ones and 0 (the default) pass, and so does a
// rounded 2.4 GHz value, which the daemon corrects with a warning.
func TestValidateLoRa(t *testing.T) {
	ch := func(bw uint32, sfs ...int) LoRaChannelConfig {
		c := LoRaChannelConfig{Serial: "s", CenterHz: 2_440_000_000, Bandwidth: bw}
		for _, sf := range sfs {
			c.SubChannels = append(c.SubChannels, LoRaSubChannelConfig{SpreadingFactor: sf})
		}
		return c
	}
	for _, tc := range []struct {
		name string
		ch   LoRaChannelConfig
		want string // "" = valid
	}{
		{"default bandwidth", ch(0, 0), ""},
		{"125 kHz", ch(125_000, 7, 12), ""},
		{"812.5 kHz", ch(812_500, 11), ""},
		{"203.125 kHz", ch(203_125, 0), ""},
		{"1625 kHz", ch(1_625_000, 5+2), ""},
		{"812 kHz written rounded", ch(812_000, 9), ""},
		{"kHz for Hz", ch(812, 9), "lora.channels[0]: bandwidth 812: the bandwidth is in Hz"},
		{"SF6", ch(812_500, 6), "lora.channels[0].sub_channels[0]: spreading_factor 6"},
		{"SF13", ch(125_000, 7, 13), "lora.channels[0].sub_channels[1]: spreading_factor 13: want 7 to 12"},
	} {
		cfg := Default()
		cfg.LoRa.Channels = []LoRaChannelConfig{tc.ch}
		errs := cfg.ValidateSection("lora")
		if tc.want == "" {
			if len(errs) != 0 {
				t.Errorf("%s: %v", tc.name, errs)
			}
			continue
		}
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), tc.want) {
			t.Errorf("%s: %v, want one error containing %q", tc.name, errs, tc.want)
		}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate %v, want %q", tc.name, err, tc.want)
		}
	}
}
