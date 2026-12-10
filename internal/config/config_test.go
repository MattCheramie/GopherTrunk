package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func u8ptr(v uint8) *uint8 { return &v }

func TestLoadDefault(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load(\"\"): %v", err)
	}
	if cfg.Log.Level != "info" {
		t.Errorf("default log level = %q, want info", cfg.Log.Level)
	}
	if cfg.SDR.SampleRate != 2_400_000 {
		t.Errorf("default sample rate = %d, want 2400000", cfg.SDR.SampleRate)
	}
}

func TestLoadYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg.yaml")
	yaml := `
log:
  level: debug
  format: json
sdr:
  sample_rate: 2400000
  devices:
    - serial: "00000001"
      role: control
      ppm: -2
trunking:
  systems:
    - name: TestSystem
      protocol: p25
      control_channels: [851000000, 852000000]
`
	if err := writeFile(path, yaml); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Log.Level != "debug" {
		t.Errorf("level = %q", cfg.Log.Level)
	}
	if len(cfg.SDR.Devices) != 1 || cfg.SDR.Devices[0].Role != "control" {
		t.Errorf("devices = %+v", cfg.SDR.Devices)
	}
	if len(cfg.Trunking.Systems) != 1 || cfg.Trunking.Systems[0].Protocol != "p25" {
		t.Errorf("systems = %+v", cfg.Trunking.Systems)
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{"ok", Default(), false},
		{"normalize apply_to recording ok", Config{Recordings: RecordingsConfig{Normalize: NormalizeConfig{Enabled: true, ApplyTo: "recording"}}}, false},
		{"normalize apply_to distributed ok", Config{Recordings: RecordingsConfig{Normalize: NormalizeConfig{Enabled: true, ApplyTo: "distributed"}}}, false},
		{"normalize apply_to both ok", Config{Recordings: RecordingsConfig{Normalize: NormalizeConfig{Enabled: true, ApplyTo: "both"}}}, false},
		{"normalize apply_to empty ok", Config{Recordings: RecordingsConfig{Normalize: NormalizeConfig{Enabled: true}}}, false},
		{"normalize apply_to invalid", Config{Recordings: RecordingsConfig{Normalize: NormalizeConfig{Enabled: true, ApplyTo: "stream"}}}, true},
		// recordings naming templates.
		{"filename_template ok", Config{Recordings: RecordingsConfig{FilenameTemplate: "{date}_{time}_{tg}_{freq}"}}, false},
		{"filename_template unknown token", Config{Recordings: RecordingsConfig{FilenameTemplate: "{date}_{tgid}"}}, true},
		{"filename_template with separator", Config{Recordings: RecordingsConfig{FilenameTemplate: "{tg}/{date}"}}, true},
		{"path_template ok", Config{Recordings: RecordingsConfig{PathTemplate: "{system}/{year}/{month}/{day}"}}, false},
		{"path_template unknown token", Config{Recordings: RecordingsConfig{PathTemplate: "{system}/{quarter}"}}, true},
		{"path_template absolute", Config{Recordings: RecordingsConfig{PathTemplate: "/abs/{system}"}}, true},
		{"bad sample rate", Config{SDR: SDRConfig{SampleRate: 100}}, true},
		// Narrow captures from wideband sources: 200 kHz is the floor
		// (issue: operator's 200 MHz/1000 exact-decimation TETRA capture);
		// RTL dongles enforce their own 225 001 Hz floor at open instead.
		{"narrow sample rate 200k", Config{SDR: SDRConfig{SampleRate: 200_000}}, false},
		{"sample rate below 200k", Config{SDR: SDRConfig{SampleRate: 199_999}}, true},
		// Wideband soapy_remote sources (issue #550): rates above the RTL
		// 3.2 MHz hardware cap are valid config, bounded at 20 MHz.
		{"wideband sample rate 10M", Config{SDR: SDRConfig{SampleRate: 10_000_000}}, false},
		{"wideband sample rate 20M", Config{SDR: SDRConfig{SampleRate: 20_000_000}}, false},
		{"sample rate above 20M", Config{SDR: SDRConfig{SampleRate: 20_000_001}}, true},
		{"bad role", Config{SDR: SDRConfig{Devices: []DeviceConfig{{Role: "bogus"}}}}, true},
		{"bad protocol", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "lte"}}}}, true},
		{"tetra protocol", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "tetra"}}}}, false},
		{"nxdn protocol", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn"}}}}, false},
		{"missing name", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Protocol: "p25"}}}}, true},
		// per-system encrypted_calls policy (issue #711).
		{"encrypted_calls empty ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{}}}}}, false},
		{"encrypted_calls follow ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "follow"}}}}}, false},
		{"encrypted_calls metadata ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "metadata", MetadataFollowMs: 1000}}}}}, false},
		{"encrypted_calls ignore ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "ignore"}}}}}, false},
		{"encrypted_calls bad mode", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "drop"}}}}}, true},
		{"data_calls empty ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25"}}}}, false},
		{"data_calls metadata ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", DataCalls: DataCallsConfig{Mode: "metadata"}}}}}, false},
		{"data_calls ignore ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", DataCalls: DataCallsConfig{Mode: "ignore"}}}}}, false},
		{"data_calls bad mode", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", DataCalls: DataCallsConfig{Mode: "drop"}}}}}, true},
		{"encrypted_calls negative follow", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "metadata", MetadataFollowMs: -1}}}}}, true},
		{"encrypted_calls recheck ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "ignore", RecheckMs: 10000}}}}}, false},
		{"encrypted_calls recheck off", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "ignore", RecheckMs: -1}}}}}, false},
		{"encrypted_calls recheck below -1", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptedCalls: EncryptedCallsConfig{Mode: "ignore", RecheckMs: -2}}}}}, true},
		{"rc4 key ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "rc4", Key: "0123456789"}}}}}}, false},
		{"arc4 alias ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "ARC4", Key: "0x AB CD EF"}}}}}}, false},
		{"missing algorithm", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Key: "abcd"}}}}}}, true},
		{"aes wrong length", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "aes", Key: "abcd"}}}}}}, true},
		{"aes-256 ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "aes-256", Key: strings.Repeat("ab", 32)}}}}}}, false},
		{"aes-128 ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "AES", Key: strings.Repeat("ab", 16)}}}}}}, false},
		{"des ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "des-ofb", Key: "0123456789abcdef"}}}}}}, false},
		{"des wrong length", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "des", Key: "0123456789"}}}}}}, true},
		{"tdes two-key ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "3des", Key: strings.Repeat("ab", 16)}}}}}}, false},
		{"tdes wrong length", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "tdes", Key: strings.Repeat("ab", 20)}}}}}}, true},
		{"unknown algorithm", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "rot13", Key: "abcd"}}}}}}, true},
		{"bad hex key", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "rc4", Key: "xyz"}}}}}}, true},
		{"empty key", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "rc4", Key: ""}}}}}}, true},
		{"duplicate key_id", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "rc4", Key: "ab"}, {KeyID: 1, Algorithm: "rc4", Key: "cd"}}}}}}, true},
		{"duplicate sdr serial", Config{SDR: SDRConfig{Devices: []DeviceConfig{{Serial: "00000006", Role: "control"}, {Serial: "00000006", Role: "voice"}}}}, true},
		{"distinct sdr serials ok", Config{SDR: SDRConfig{Devices: []DeviceConfig{{Serial: "00000001", Role: "control"}, {Serial: "00000002", Role: "voice"}}}}, false},
		{"empty sdr serials ok", Config{SDR: SDRConfig{Devices: []DeviceConfig{{Role: "control"}, {Role: "voice"}}}}, false},
		{"oversized key", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", EncryptionKeys: []EncryptionKeyConfig{{KeyID: 1, Algorithm: "rc4", Key: strings.Repeat("ab", 33)}}}}}}, true},
		// p25_band_plan: the operator's escape hatch for sites that
		// never broadcast IDEN_UP for some channel ID (issue #345).
		{"band_plan ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", P25BandPlan: []P25BandPlanEntryConfig{{ChannelID: 10, BaseHz: 425_262_500, SpacingHz: 6250, TxOffsetHz: 4_000_000, BandwidthHz: 12500}}}}}}, false},
		{"band_plan channel_id too high", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", P25BandPlan: []P25BandPlanEntryConfig{{ChannelID: 16, BaseHz: 1, SpacingHz: 1}}}}}}, true},
		{"band_plan duplicate channel_id", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", P25BandPlan: []P25BandPlanEntryConfig{{ChannelID: 3, BaseHz: 1, SpacingHz: 1}, {ChannelID: 3, BaseHz: 2, SpacingHz: 2}}}}}}, true},
		{"band_plan zero spacing", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", P25BandPlan: []P25BandPlanEntryConfig{{ChannelID: 3, BaseHz: 1, SpacingHz: 0}}}}}}, true},
		{"band_plan tdma 2 slots ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", P25BandPlan: []P25BandPlanEntryConfig{{ChannelID: 3, BaseHz: 762_006_250, SpacingHz: 12_500, SlotsPerCarrier: 2}}}}}}, false},
		{"band_plan tdma 3 slots", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", P25BandPlan: []P25BandPlanEntryConfig{{ChannelID: 3, BaseHz: 1, SpacingHz: 1, SlotsPerCarrier: 3}}}}}}, true},
		{"band_plan zero base", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", P25BandPlan: []P25BandPlanEntryConfig{{ChannelID: 3, BaseHz: 0, SpacingHz: 1}}}}}}, true},
		// dmr_band_plan: DMR Tier III LCN→frequency resolver. Exactly one
		// of linear / table is required; without it T3 voice grants drop.
		{"dmr band_plan linear ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{Linear: &DMRLinearBandPlanConfig{BaseHz: 866_000_000, SpacingHz: 25_000, Offset: 1}}}}}}, false},
		{"dmr band_plan table ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{Table: []DMRBandPlanTableEntryConfig{{LCN: 1, FreqHz: 866_000_000}, {LCN: 2, FreqHz: 866_025_000}}}}}}}, false},
		{"dmr band_plan both linear and table", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{Linear: &DMRLinearBandPlanConfig{BaseHz: 1, SpacingHz: 1}, Table: []DMRBandPlanTableEntryConfig{{LCN: 1, FreqHz: 1}}}}}}}, true},
		{"dmr band_plan empty", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{}}}}}, true},
		{"dmr band_plan linear zero spacing", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{Linear: &DMRLinearBandPlanConfig{BaseHz: 1, SpacingHz: 0}}}}}}, true},
		{"dmr band_plan linear zero base", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{Linear: &DMRLinearBandPlanConfig{BaseHz: 0, SpacingHz: 1}}}}}}, true},
		{"dmr band_plan table zero freq", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{Table: []DMRBandPlanTableEntryConfig{{LCN: 1, FreqHz: 0}}}}}}}, true},
		{"dmr band_plan table duplicate lcn", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRBandPlan: &DMRBandPlanConfig{Table: []DMRBandPlanTableEntryConfig{{LCN: 1, FreqHz: 1}, {LCN: 1, FreqHz: 2}}}}}}}, true},
		// color_code: conventional DMR (IPSC / linked-repeater) colour-code
		// hard filter. Valid 0..15 on dmr-tier2/dmr-tier1 only.
		{"color_code on dmr-tier2 ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2", DMRColorCode: u8ptr(12)}}}}, false},
		{"color_code on dmr-tier1 ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier1", DMRColorCode: u8ptr(0)}}}}, false},
		{"color_code out of range", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2", DMRColorCode: u8ptr(16)}}}}, true},
		{"color_code on trunked dmr rejected", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr", DMRColorCode: u8ptr(1), DMRBandPlan: &DMRBandPlanConfig{Linear: &DMRLinearBandPlanConfig{BaseHz: 1, SpacingHz: 1}}}}}}, true},
		{"color_code on p25 rejected", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "p25", DMRColorCode: u8ptr(1)}}}}, true},
		{"nxdn band_plan linear ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn", NXDNBandPlan: &NXDNBandPlanConfig{Linear: &NXDNLinearBandPlanConfig{BaseHz: 461_000_000, SpacingHz: 12_500, Offset: 1}}}}}}, false},
		{"nxdn band_plan table ok", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn", NXDNBandPlan: &NXDNBandPlanConfig{Table: []NXDNBandPlanTableEntryConfig{{Channel: 1, FreqHz: 461_000_000}, {Channel: 2, FreqHz: 461_012_500}}}}}}}, false},
		{"nxdn band_plan both linear and table", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn", NXDNBandPlan: &NXDNBandPlanConfig{Linear: &NXDNLinearBandPlanConfig{BaseHz: 1, SpacingHz: 1}, Table: []NXDNBandPlanTableEntryConfig{{Channel: 1, FreqHz: 1}}}}}}}, true},
		{"nxdn band_plan empty", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn", NXDNBandPlan: &NXDNBandPlanConfig{}}}}}, true},
		{"nxdn band_plan linear zero spacing", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn", NXDNBandPlan: &NXDNBandPlanConfig{Linear: &NXDNLinearBandPlanConfig{BaseHz: 1, SpacingHz: 0}}}}}}, true},
		{"nxdn band_plan table duplicate channel", Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn", NXDNBandPlan: &NXDNBandPlanConfig{Table: []NXDNBandPlanTableEntryConfig{{Channel: 1, FreqHz: 1}, {Channel: 1, FreqHz: 2}}}}}}}, true},
		// wideband role: pin a dongle to a centre frequency and list
		// per-repeater carriers inside its IQ bandwidth. Stage 2 added
		// DMR Tier II conventional; Stage 3 added DMR Tier III trunked
		// control channel.
		{"wideband T2 ok", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "regional-t2"},
					{FrequencyHz: 453_775_000, System: "regional-t2"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "regional-t2", Protocol: "dmr-tier2"}}},
		}, false},
		{"wideband T3 ok", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_775_000, System: "regional-t3"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-t3", Protocol: "dmr",
				ControlChannels: []uint32{453_775_000},
			}}},
		}, false},
		{"wideband T3 channel not in CC list", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "regional-t3"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-t3", Protocol: "dmr",
				ControlChannels: []uint32{453_775_000}, // doesn't include 453_125_000
			}}},
		}, true},
		{"wideband mixed T2 + T3", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "regional-t2"},
					{FrequencyHz: 453_775_000, System: "regional-t3"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{
				{Name: "regional-t2", Protocol: "dmr-tier2"},
				{Name: "regional-t3", Protocol: "dmr", ControlChannels: []uint32{453_775_000}},
			}},
		}, false},
		{"wideband TETRA ok", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 467_900_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 467_912_500, System: "tetra-net"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "tetra-net", Protocol: "tetra",
				ControlChannels: []uint32{467_912_500},
			}}},
		}, false},
		{"wideband mixed T3 + TETRA", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 460_000_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 459_775_000, System: "regional-t3"},
					{FrequencyHz: 460_212_500, System: "tetra-net"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{
				{Name: "regional-t3", Protocol: "dmr", ControlChannels: []uint32{459_775_000}},
				{Name: "tetra-net", Protocol: "tetra", ControlChannels: []uint32{460_212_500}},
			}},
		}, false},
		{"wideband TETRA channel not in CC list", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 467_900_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 467_800_000, System: "tetra-net"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "tetra-net", Protocol: "tetra",
				ControlChannels: []uint32{467_912_500}, // doesn't include 467_800_000
			}}},
		}, true},
		{"wideband missing serial", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "x"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2"}}},
		}, true},
		{"wideband missing center", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband",
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "x"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2"}}},
		}, true},
		{"wideband missing channels", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
			}}},
		}, true},
		{"wideband channel out of band", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 460_000_000, System: "x"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2"}}},
		}, true},
		{"wideband unknown system", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "nope"},
				},
			}}},
		}, true},
		// P25 Phase 1 wideband CC tap (parallel to the T3 case above):
		// channel must sit on one of the system's declared
		// control_channels because a Phase 1 trunked control channel
		// IS one.
		{"wideband P25 Phase 1 ok", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 851_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 851_037_500, System: "regional-p25"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-p25", Protocol: "p25",
				ControlChannels: []uint32{851_037_500},
			}}},
		}, false},
		{"wideband P25 Phase 1 channel not in CC list", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 851_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 851_125_000, System: "regional-p25"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-p25", Protocol: "p25",
				ControlChannels: []uint32{851_037_500},
			}}},
		}, true},
		{"wideband P25 Phase 2 ok", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 851_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 851_006_250, System: "regional-p2"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-p2", Protocol: "p25-phase2",
				ControlChannels: []uint32{851_006_250},
			}}},
		}, false},
		// voice_taps: virtual voice DDC tap count per wideband
		// dongle. 0 disables (default); 1-8 allocates that many.
		{"wideband voice_taps in range", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 851_500_000, VoiceTaps: 4,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 851_037_500, System: "regional-p25"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-p25", Protocol: "p25",
				ControlChannels: []uint32{851_037_500},
			}}},
		}, false},
		// No hard upper bound on voice_taps: a high count validates
		// (the daemon warns about CPU above 16 at tap-build time).
		{"wideband voice_taps high count allowed", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 851_500_000, VoiceTaps: 28,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 851_037_500, System: "regional-p25"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-p25", Protocol: "p25",
				ControlChannels: []uint32{851_037_500},
			}}},
		}, false},
		{"wideband voice_taps negative", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 851_500_000, VoiceTaps: -1,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 851_037_500, System: "regional-p25"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "regional-p25", Protocol: "p25",
				ControlChannels: []uint32{851_037_500},
			}}},
		}, true},
		// Non-trunked protocols are still rejected — wideband doesn't
		// host NXDN / EDACS / etc. yet.
		{"wideband unsupported protocol", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "edacs-sys"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "edacs-sys", Protocol: "edacs"}}},
		}, true},
		{"wideband NXDN ok", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "nxdn-sys"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "nxdn-sys", Protocol: "nxdn",
				ControlChannels: []uint32{453_125_000},
			}}},
		}, false},
		{"wideband NXDN channel not in CC list", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "nxdn-sys"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{
				Name: "nxdn-sys", Protocol: "nxdn",
				ControlChannels: []uint32{453_775_000},
			}}},
		}, true},
		{"wideband duplicate frequency", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000,
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "x"},
					{FrequencyHz: 453_125_000, System: "x"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2"}}},
		}, true},
		{"wideband bad strategy", Config{
			SDR: SDRConfig{SampleRate: 2_400_000, Devices: []DeviceConfig{{
				Serial: "00000010", Role: "wideband", CenterFreqHz: 453_500_000, TunerStrategy: "magic",
				Channels: []DeviceChannelConfig{
					{FrequencyHz: 453_125_000, System: "x"},
				},
			}}},
			Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "dmr-tier2"}}},
		}, true},
		// web.tabs: turn off nav items. Known keys (in any state) are
		// fine; an unknown key is rejected so typos surface at load.
		{"web tabs known ok", Config{Web: WebConfig{Tabs: map[string]bool{"pagers": false, "metrics": true}}}, false},
		{"web tabs unknown key", Config{Web: WebConfig{Tabs: map[string]bool{"pagerz": false}}}, true},
		// sidecar: an opaque external IQ producer, so the rate must be declared
		// (nothing can probe for it) and the transport/format must be ones the
		// driver actually implements.
		{"sidecar ok", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{DataAddr: "127.0.0.1:5001", SampleRateHz: 2_400_000}}}}, false},
		{"sidecar fifo ok", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{Transport: "unix_pipe", DataAddr: "/tmp/iq.fifo", SampleRateHz: 2_400_000}}}}, false},
		{"sidecar complex64 ok", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{DataAddr: "h:1", Format: "complex64", SampleRateHz: 1}}}}, false},
		{"sidecar missing data_addr rejected", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{SampleRateHz: 1}}}}, true},
		{"sidecar missing sample rate rejected", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{DataAddr: "h:1"}}}}, true},
		{"sidecar bad transport rejected", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{DataAddr: "h:1", Transport: "smoke-signal", SampleRateHz: 1}}}}, true},
		{"sidecar bad format rejected", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{DataAddr: "h:1", Format: "u8", SampleRateHz: 1}}}}, true},
		{"sidecar bad role rejected", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{DataAddr: "h:1", Role: "listener", SampleRateHz: 1}}}}, true},
		{"sidecar inverted freq range rejected", Config{SDR: SDRConfig{Sidecar: []SidecarConfig{{DataAddr: "h:1", SampleRateHz: 1, FreqMinHz: 900_000_000, FreqMaxHz: 100_000_000}}}}, true},
		// A network source sharing a serial with another network source
		// collides; sharing it with an sdr.devices entry makes that entry
		// the source's plan (#1404, remote_plan_test.go).
		{"sidecar serial collides with rtl_tcp", Config{SDR: SDRConfig{
			RTLTCP:  []RTLTCPConfig{{Addr: "h:2", Serial: "dup"}},
			Sidecar: []SidecarConfig{{DataAddr: "h:1", SampleRateHz: 1, Serial: "dup"}},
		}}, true},
		{"sidecar planned by sdr.devices", Config{SDR: SDRConfig{
			Devices: []DeviceConfig{{Serial: "dup"}},
			Sidecar: []SidecarConfig{{DataAddr: "h:1", SampleRateHz: 1, Serial: "dup"}},
		}}, false},
		// soapy_remote args: SoapySDR make() kwargs as "k=v,k=v" (issue #542).
		{"soapy args ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "rx_subdev_spec=A:0"}}}}, false},
		// antenna= in args reaches make() only and never sets the per-RX-channel
		// port, so it is rejected with a pointer at the antenna: list.
		{"soapy antenna in args rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "rx_subdev_spec=A:0,antenna=RX1"}}}}, true},
		{"soapy args malformed", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "rx_subdev_spec"}}}}, true},
		// soapy_remote args must not carry SoapyRemote stream knobs: GT builds
		// the SETUP_STREAM frame itself and ignores remote:* in make() args, so
		// they belong in the dedicated stream_* keys, not args (issue #876).
		{"soapy args remote:mtu rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "remote:mtu=8000"}}}}, true},
		{"soapy args remote:window rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "remote:window=16777216"}}}}, true},
		{"soapy args remote:prot rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "remote:prot=tcp"}}}}, true},
		{"soapy args remote:mtu mixed rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "antenna=RX1,remote:mtu=8000"}}}}, true},
		// UHD frame-size make() args are legitimate and stay allowed.
		{"soapy args recv_frame_size ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "num_recv_frames=512,recv_frame_size=16384"}}}}, false},
		// sdr.input_sample_rate pre-decimation: must be an exact integer multiple
		// of sample_rate; 0 / equal disables it.
		{"input rate exact multiple ok", Config{SDR: SDRConfig{SampleRate: 2_500_000, InputSampleRate: 10_000_000}}, false},
		{"input rate zero ok", Config{SDR: SDRConfig{SampleRate: 2_500_000, InputSampleRate: 0}}, false},
		{"input rate equal ok", Config{SDR: SDRConfig{SampleRate: 2_500_000, InputSampleRate: 2_500_000}}, false},
		{"input rate non-integer rejected", Config{SDR: SDRConfig{SampleRate: 2_400_000, InputSampleRate: 10_000_000}}, true},
		{"input rate below sample rate rejected", Config{SDR: SDRConfig{SampleRate: 2_500_000, InputSampleRate: 1_000_000}}, true},
		{"input rate above 20 MHz rejected", Config{SDR: SDRConfig{SampleRate: 1_000_000, InputSampleRate: 24_000_000}}, true},
		// soapy_remote diversity (issue #1062): "" / "mrc" ok, anything else rejected.
		{"soapy diversity mrc ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc"}}}}, false},
		{"soapy diversity empty ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: ""}}}}, false},
		{"soapy diversity bad rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "selection"}}}}, true},
		{"soapy diversity mrc-static ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc-static"}}}}, false},
		// diversity_capture_seconds allows up to 120 s: at narrowband rates
		// (200 kS/s ≈ 0.8 MB/s per branch) a long capture is cheap and is what
		// the offline combiner A/B needs, and the 1 GiB per-branch cap in the
		// branch recorder bounds high rates regardless. The 90 s case is the
		// reporter's exact config, rejected under the old 1..60 bound.
		{"soapy diversity capture 90s ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", DiversityCapture: "mrc_autocaptures/", DiversityCaptureSeconds: 90}}}}, false},
		{"soapy diversity capture 120s ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", DiversityCapture: "mrc_autocaptures/", DiversityCaptureSeconds: 120}}}}, false},
		// 10 Sep request: long FLAC captures are cheap, so the ceiling is 1200 s.
		{"soapy diversity capture 1200s ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", DiversityCapture: "mrc_autocaptures/", DiversityCaptureSeconds: 1200}}}}, false},
		{"soapy diversity capture 1201s rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", DiversityCapture: "mrc_autocaptures/", DiversityCaptureSeconds: 1201}}}}, true},
		{"soapy diversity capture negative rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", DiversityCapture: "mrc_autocaptures/", DiversityCaptureSeconds: -5}}}}, true},
		{"soapy diversity capture seconds without prefix rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", DiversityCaptureSeconds: 30}}}}, true},
		// The escape hatch still opens two RX channels, so a per-channel antenna
		// pair must stay legal under it.
		{"soapy antennas pair ok under mrc-static", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc-static", Antennas: []string{"RX1", "RX2"}}}}}, false},
		// antennas[]: one is fine single-channel; two require mrc; >2 and empties rejected.
		{"soapy antennas single ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Antennas: []string{"RX2"}}}}}, false},
		{"soapy antennas two with mrc ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", Antennas: []string{"RX1", "RX2"}}}}}, false},
		{"soapy antennas two without mrc rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Antennas: []string{"RX1", "RX2"}}}}}, true},
		{"soapy antennas three rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", Antennas: []string{"RX1", "RX2", "RX3"}}}}}, true},
		{"soapy antennas empty entry rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Antennas: []string{""}}}}}, true},
		{"soapy antennas conflict with args rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Args: "antenna=RX1", Antennas: []string{"RX2"}}}}}, true},
		// antenna: is the primary spelling and follows the same rules as the
		// legacy antennas: alias — single ok non-diversity, a pair needs mrc.
		{"soapy antenna single ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Antenna: []string{"RX1"}}}}}, false},
		{"soapy antenna pair with mrc ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Diversity: "mrc", Antenna: []string{"RX1", "RX2"}}}}}, false},
		{"soapy antenna pair without mrc rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Antenna: []string{"RX1", "RX2"}}}}}, true},
		{"soapy antenna empty entry rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Antenna: []string{""}}}}}, true},
		// Setting both spellings is ambiguous.
		{"soapy antenna and antennas both rejected", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", Antenna: []string{"RX1"}, Antennas: []string{"RX2"}}}}}, true},
		// soapy_remote stream_mtu: 0 = default; a real MTU is fine; out-of-range fails.
		{"soapy stream_mtu zero ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1"}}}}, false},
		{"soapy stream_mtu valid", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", StreamMTU: 8192}}}}, false},
		{"soapy stream_mtu too small", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", StreamMTU: 10}}}}, true},
		{"soapy stream_mtu too large", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", StreamMTU: 1 << 21}}}}, true},
		// soapy_remote stream_window: 0 = default; a real window is fine;
		// out-of-range or below the MTU fails.
		{"soapy stream_window zero ok", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1"}}}}, false},
		{"soapy stream_window valid", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", StreamWindow: 16 << 20}}}}, false},
		{"soapy stream_window too small", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", StreamWindow: 1024}}}}, true},
		{"soapy stream_window too large", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", StreamWindow: 512 << 20}}}}, true},
		{"soapy stream_window below mtu", Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{{Addr: "h:1", StreamMTU: 1 << 20, StreamWindow: 1 << 16}}}}, true},
		// ka9q_radio: addr + ssrc required; role/encoding/channels constrained.
		{"ka9q ok", Config{SDR: SDRConfig{Ka9qRadio: []Ka9qRadioConfig{{Addr: "hf.local", SSRC: 162550}}}}, false},
		{"ka9q ok full", Config{SDR: SDRConfig{Ka9qRadio: []Ka9qRadioConfig{{Addr: "239.1.2.3:5006", SSRC: 1, Role: "control", Encoding: "f32le", Channels: 2}}}}, false},
		{"ka9q missing addr", Config{SDR: SDRConfig{Ka9qRadio: []Ka9qRadioConfig{{SSRC: 1}}}}, true},
		{"ka9q missing ssrc", Config{SDR: SDRConfig{Ka9qRadio: []Ka9qRadioConfig{{Addr: "hf.local"}}}}, true},
		{"ka9q bad role", Config{SDR: SDRConfig{Ka9qRadio: []Ka9qRadioConfig{{Addr: "hf.local", SSRC: 1, Role: "nope"}}}}, true},
		{"ka9q bad encoding", Config{SDR: SDRConfig{Ka9qRadio: []Ka9qRadioConfig{{Addr: "hf.local", SSRC: 1, Encoding: "opus"}}}}, true},
		{"ka9q bad channels", Config{SDR: SDRConfig{Ka9qRadio: []Ka9qRadioConfig{{Addr: "hf.local", SSRC: 1, Channels: 3}}}}, true},
		// iio (Pluto over iiod): addr required; rate floor; bandwidth range; serial collisions.
		{"iio ok", Config{SDR: SDRConfig{IIO: []IIOConfig{{Addr: "192.168.2.1"}}}}, false},
		{"iio ok full", Config{SDR: SDRConfig{SampleRate: 2_400_000, IIO: []IIOConfig{{Addr: "ip:192.168.2.1", Serial: "plutosky", Role: "control", Gain: "400", RFBandwidthHz: 2_000_000, RFPort: "A_BALANCED"}}}}, false},
		{"iio missing addr", Config{SDR: SDRConfig{IIO: []IIOConfig{{Serial: "p"}}}}, true},
		{"iio bad role", Config{SDR: SDRConfig{IIO: []IIOConfig{{Addr: "192.168.2.1", Role: "wideband-ish"}}}}, true},
		{"iio rate below AD9361 floor", Config{SDR: SDRConfig{SampleRate: 250_000, IIO: []IIOConfig{{Addr: "192.168.2.1"}}}}, true},
		{"iio bad bandwidth", Config{SDR: SDRConfig{IIO: []IIOConfig{{Addr: "192.168.2.1", RFBandwidthHz: 100_000}}}}, true},
		{"iio serial collides", Config{SDR: SDRConfig{RTLTCP: []RTLTCPConfig{{Addr: "h:2", Serial: "x"}}, IIO: []IIOConfig{{Addr: "192.168.2.1", Serial: "x"}}}}, true},
		{"ka9q serial collides", Config{SDR: SDRConfig{RTLTCP: []RTLTCPConfig{{Addr: "h:2", Serial: "x"}}, Ka9qRadio: []Ka9qRadioConfig{{Addr: "hf.local", SSRC: 1, Serial: "x"}}}}, true},
		{"iio planned by sdr.devices", Config{SDR: SDRConfig{Devices: []DeviceConfig{{Serial: "x"}}, IIO: []IIOConfig{{Addr: "192.168.2.1", Serial: "x"}}}}, false},
		// baseband.auto_record: event-triggered raw-IQ capture.
		{"auto_record disabled ignores fields", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Format: "bogus"}}}, false},
		{"auto_record concurrent ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, OnConcurrentCalls: 2}}}, false},
		{"auto_record manual-only ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8}}}, false},
		{"auto_record cs16 ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 4, Format: "cs16", OnEncrypted: true}}}, false},
		{"auto_record cooldown ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 4, Cooldown: "5s", OnEmergency: true}}}, false},
		{"auto_record missing dir", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Seconds: 8, OnNoVoiceDevice: true}}}, true},
		{"auto_record zero seconds", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", OnConcurrentCalls: 2}}}, true},
		{"auto_record wav ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Format: "wav", OnEncrypted: true}}}, false},
		{"auto_record flac ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Format: "flac", OnEncrypted: true}}}, false},
		{"auto_record bad format", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Format: "mp3", OnEncrypted: true}}}, true},
		{"voice_iq_debug flac ok", Config{Baseband: BasebandConfig{VoiceIQDebug: VoiceIQDebugConfig{Enabled: true, Dir: "iq", Format: "flac"}}}, false},
		{"voice_iq_debug bad format", Config{Baseband: BasebandConfig{VoiceIQDebug: VoiceIQDebugConfig{Enabled: true, Dir: "iq", Format: "mp3"}}}, true},
		{"auto_record tap ddc ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Tap: "ddc", OnConcurrentCalls: 2}}}, false},
		{"auto_record tap wideband ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Tap: "wideband"}}}, false},
		{"auto_record bad tap", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Tap: "narrowband"}}}, true},
		{"auto_record wideband decimate ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Tap: "wideband", Decimate: 5, OnConcurrentCalls: 2}}}, false},
		{"auto_record decimate default tap ok", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Decimate: 4}}}, false},
		{"auto_record negative decimate", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Decimate: -1}}}, true},
		{"auto_record decimate with ddc tap rejected", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Tap: "ddc", Decimate: 5}}}, true},
		{"auto_record bad cooldown", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, Cooldown: "soon", OnEncrypted: true}}}, true},
		{"auto_record negative concurrent", Config{Baseband: BasebandConfig{AutoRecord: BasebandAutoRecordConfig{Enabled: true, Dir: "iq", Seconds: 8, OnConcurrentCalls: -1}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withControlChannel(&tc.cfg)
			err := tc.cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

// withControlChannel gives every system that has no control channel (none
// listed, none derivable from wideband channels) one, so a fixture written
// to test some other field is a config the daemon could start. The
// control-channel rule itself is pinned by
// system_control_channels_validate_test.go.
func withControlChannel(cfg *Config) {
	systems := append([]SystemConfig(nil), cfg.Trunking.Systems...)
	for i := range systems {
		if len(systems[i].EffectiveControlChannels(cfg.SDR.Devices)) == 0 {
			systems[i].ControlChannels = []uint32{851_012_500}
		}
	}
	cfg.Trunking.Systems = systems
}

// TestSoapyRemoteDeviceArgs covers the device-args config block (issue #542):
// the "k=v,k=v" Args string merges with the Driver shorthand into make() kwargs.
func TestNormalizeApplyToRouting(t *testing.T) {
	cases := []struct {
		applyTo           string
		enabled           bool
		wantRec, wantDist bool
	}{
		{"", true, true, false},
		{"recording", true, true, false},
		{"distributed", true, false, true},
		{"both", true, true, true},
		{"recording", false, false, false}, // disabled overrides
		{"both", false, false, false},
	}
	for _, tc := range cases {
		n := NormalizeConfig{Enabled: tc.enabled, ApplyTo: tc.applyTo}
		if got := n.AppliesToRecording(); got != tc.wantRec {
			t.Errorf("apply_to=%q enabled=%v: AppliesToRecording=%v want %v", tc.applyTo, tc.enabled, got, tc.wantRec)
		}
		if got := n.AppliesToDistributed(); got != tc.wantDist {
			t.Errorf("apply_to=%q enabled=%v: AppliesToDistributed=%v want %v", tc.applyTo, tc.enabled, got, tc.wantDist)
		}
	}
}

func TestSoapyRemoteDeviceArgs(t *testing.T) {
	cases := []struct {
		name    string
		cfg     SoapyRemoteConfig
		want    map[string]string
		wantErr bool
	}{
		{"empty", SoapyRemoteConfig{}, nil, false},
		{"driver only", SoapyRemoteConfig{Driver: "uhd"}, map[string]string{"driver": "uhd"}, false},
		{"args only", SoapyRemoteConfig{Args: "antenna=RX1"}, map[string]string{"antenna": "RX1"}, false},
		{
			"driver and args merge",
			SoapyRemoteConfig{Driver: "uhd", Args: "rx_subdev_spec=A:0,antenna=RX1"},
			map[string]string{"driver": "uhd", "rx_subdev_spec": "A:0", "antenna": "RX1"},
			false,
		},
		{
			"explicit driver in args wins",
			SoapyRemoteConfig{Driver: "uhd", Args: "driver=lime"},
			map[string]string{"driver": "lime"},
			false,
		},
		{
			"whitespace trimmed and empty segments skipped",
			SoapyRemoteConfig{Args: " antenna = RX1 , , gain = 30 "},
			map[string]string{"antenna": "RX1", "gain": "30"},
			false,
		},
		{"malformed missing equals", SoapyRemoteConfig{Args: "rx_subdev_spec"}, nil, true},
		{"malformed empty key", SoapyRemoteConfig{Args: "=value"}, nil, true},
		{
			"master clock injected as Hz string",
			SoapyRemoteConfig{Driver: "uhd", MasterClockHz: 61_440_000},
			map[string]string{"driver": "uhd", "master_clock_rate": "61440000"},
			false,
		},
		{
			"explicit master_clock_rate in args wins",
			SoapyRemoteConfig{MasterClockHz: 61_440_000, Args: "master_clock_rate=30720000"},
			map[string]string{"master_clock_rate": "30720000"},
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.cfg.DeviceArgs()
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("DeviceArgs() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSoapyRemoteEffectiveAntennas(t *testing.T) {
	cases := []struct {
		name string
		cfg  SoapyRemoteConfig
		want []string
	}{
		{"neither", SoapyRemoteConfig{}, nil},
		{"antenna primary", SoapyRemoteConfig{Antenna: []string{"RX1"}}, []string{"RX1"}},
		{"antennas legacy", SoapyRemoteConfig{Antennas: []string{"RX2"}}, []string{"RX2"}},
		// Both is rejected by validation; the accessor still prefers the primary
		// antenna: spelling so behaviour is defined either way.
		{"antenna wins over antennas", SoapyRemoteConfig{Antenna: []string{"RX1"}, Antennas: []string{"RX2"}}, []string{"RX1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveAntennas(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("EffectiveAntennas() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWebConfigHiddenTabs(t *testing.T) {
	w := WebConfig{Tabs: map[string]bool{
		"pagers":  false,
		"metrics": false,
		"aprs":    true, // explicitly visible — not hidden
	}}
	got := w.HiddenTabs()
	want := []string{"metrics", "pagers"} // sorted, value==false only
	if len(got) != len(want) {
		t.Fatalf("HiddenTabs() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("HiddenTabs() = %v, want %v", got, want)
		}
	}
	// Nil/empty map hides nothing.
	if h := (WebConfig{}).HiddenTabs(); len(h) != 0 {
		t.Fatalf("empty WebConfig.HiddenTabs() = %v, want none", h)
	}
}

func TestWebConfigIDBase(t *testing.T) {
	// Default (unset) and any unrecognised value fall back to hex.
	for _, in := range []string{"", "hex", "HEX", "bogus"} {
		if got := (WebConfig{IDBase: in}).IDBaseOrDefault(); got != "hex" {
			t.Errorf("IDBaseOrDefault(%q) = %q, want hex", in, got)
		}
	}
	if got := (WebConfig{IDBase: "dec"}).IDBaseOrDefault(); got != "dec" {
		t.Errorf("IDBaseOrDefault(dec) = %q, want dec", got)
	}

	// validateWeb accepts hex/dec/empty and rejects anything else.
	for _, ok := range []string{"", "hex", "dec"} {
		if errs := (Config{Web: WebConfig{IDBase: ok}}).validateWeb(); len(errs) != 0 {
			t.Errorf("validateWeb id_base=%q errored: %v", ok, errs)
		}
	}
	if errs := (Config{Web: WebConfig{IDBase: "octal"}}).validateWeb(); len(errs) == 0 {
		t.Error("validateWeb id_base=octal: want error, got none")
	}
}

func writeFile(path, data string) error {
	return writeFileImpl(path, []byte(data))
}

// TestResolvePathsDiversityCapture pins two properties of the
// sdr.soapy_remote[].diversity_capture prefix: it is anchored to the config
// file's directory like every other output path (it used to be the one path
// resolved against the daemon's CWD), and a trailing separator — the
// operator's "drop captures into this directory" spelling — survives
// resolution so the branch recorder can still tell directory from filename
// prefix (filepath.Join would silently strip it).
func TestResolvePathsDiversityCapture(t *testing.T) {
	c := Config{SDR: SDRConfig{SoapyRemote: []SoapyRemoteConfig{
		{DiversityCapture: "mrc_autocaptures/"},
		{DiversityCapture: "captures/cap1"},
		{DiversityCapture: ""},
	}}}
	c.resolvePaths(filepath.Join("/", "etc", "gt"))

	want0 := filepath.Join("/", "etc", "gt", "mrc_autocaptures") + string(os.PathSeparator)
	if got := c.SDR.SoapyRemote[0].DiversityCapture; got != want0 {
		t.Errorf("trailing-separator prefix resolved to %q, want %q", got, want0)
	}
	want1 := filepath.Join("/", "etc", "gt", "captures", "cap1")
	if got := c.SDR.SoapyRemote[1].DiversityCapture; got != want1 {
		t.Errorf("file prefix resolved to %q, want %q", got, want1)
	}
	if got := c.SDR.SoapyRemote[2].DiversityCapture; got != "" {
		t.Errorf("empty prefix became %q", got)
	}
}

// TestValidateRecordingFormats pins the two new container-format keys:
// recordings.format (per-call voice recordings) and baseband.record[].format
// (baseband IQ recordings) accept wav/flac and reject anything else.
func TestValidateRecordingFormats(t *testing.T) {
	base := func() Config {
		var c Config
		c.SDR.Devices = []DeviceConfig{{Serial: "A"}}
		return c
	}

	c := base()
	c.Recordings.Format = "flac"
	if errs := c.validateRecordings(); len(errs) != 0 {
		t.Fatalf("recordings.format flac rejected: %v", errs)
	}
	c.Recordings.Format = "mp3"
	if errs := c.validateRecordings(); len(errs) == 0 {
		t.Fatal("recordings.format mp3 should be rejected")
	}

	c = base()
	c.Baseband.Record = []BasebandRecordConfig{{Serial: "A", Dir: "x", Format: "flac"}}
	if errs := c.validateBaseband(); len(errs) != 0 {
		t.Fatalf("baseband.record format flac rejected: %v", errs)
	}
	c.Baseband.Record[0].Format = "ogg"
	if errs := c.validateBaseband(); len(errs) == 0 {
		t.Fatal("baseband.record format ogg should be rejected")
	}
	if got := c.Baseband.Record[0].RecordFormat(); got != "ogg" {
		t.Fatalf("RecordFormat() = %q, want the raw value back", got)
	}
	c.Baseband.Record[0].Format = ""
	if got := c.Baseband.Record[0].RecordFormat(); got != "wav" {
		t.Fatalf("RecordFormat() default = %q, want wav", got)
	}
}

// TestValidateFMChannelBandwidth pins the analog-FM channel bandwidth range
// (recordings.fm_channel_bandwidth_hz, issue #1184): 0 is allowed (legacy
// default), the 2500..50000 band is accepted, and values outside it are
// rejected.
func TestValidateFMChannelBandwidth(t *testing.T) {
	base := func() Config {
		var c Config
		c.SDR.Devices = []DeviceConfig{{Serial: "A"}}
		return c
	}
	for _, hz := range []int{0, 2500, 12500, 25000, 50000} {
		c := base()
		c.Recordings.FMChannelBandwidthHz = hz
		if errs := c.validateRecordings(); len(errs) != 0 {
			t.Errorf("fm_channel_bandwidth_hz=%d rejected: %v", hz, errs)
		}
	}
	for _, hz := range []int{2499, 50001, -1, 100} {
		c := base()
		c.Recordings.FMChannelBandwidthHz = hz
		if errs := c.validateRecordings(); len(errs) == 0 {
			t.Errorf("fm_channel_bandwidth_hz=%d should be rejected", hz)
		}
	}
}

// TestEncryptionKeyScrambler pins the NXDN scrambler key form (issue
// #1261): algorithm "scrambler" (and its aliases) takes the radio's decimal
// 15-bit key, 1..32767, and KeyBytes returns it big-endian; it may sit on
// a digital conventional channel but not an analog one.
func TestEncryptionKeyScrambler(t *testing.T) {
	for _, c := range []struct {
		k    EncryptionKeyConfig
		ok   bool
		want uint16
	}{
		{EncryptionKeyConfig{KeyID: 3, Algorithm: "scrambler", Key: "32767"}, true, 32767},
		{EncryptionKeyConfig{KeyID: 1, Algorithm: "NXDN", Key: " 12345 "}, true, 12345},
		{EncryptionKeyConfig{KeyID: 1, Algorithm: "nxdn-scrambler", Key: "0x7fff"}, true, 32767},
		{EncryptionKeyConfig{KeyID: 1, Algorithm: "scrambler", Key: "0"}, false, 0},
		{EncryptionKeyConfig{KeyID: 1, Algorithm: "scrambler", Key: "32768"}, false, 0},
		{EncryptionKeyConfig{KeyID: 1, Algorithm: "scrambler", Key: "abcd"}, false, 0},
		{EncryptionKeyConfig{KeyID: 64, Algorithm: "scrambler", Key: "5"}, false, 0},
	} {
		err := c.k.Validate()
		if (err == nil) != c.ok {
			t.Errorf("%+v: Validate = %v, want ok=%v", c.k, err, c.ok)
			continue
		}
		if !c.ok {
			continue
		}
		if c.k.NormalizedAlgorithm() != "scrambler" {
			t.Errorf("%+v: algorithm %q", c.k, c.k.NormalizedAlgorithm())
		}
		b, err := c.k.KeyBytes()
		if err != nil || len(b) != 2 || uint16(b[0])<<8|uint16(b[1]) != c.want {
			t.Errorf("%+v: KeyBytes = %x %v, want %d", c.k, b, err, c.want)
		}
	}
	keys := []EncryptionKeyConfig{{KeyID: 3, Algorithm: "scrambler", Key: "32767"}}
	if err := validateConvChannel(0, ConvChannelConfig{FrequencyHz: 447_100_000, Mode: "nxdn", EncryptionKeys: keys}); err != nil {
		t.Errorf("nxdn channel with scrambler keys: %v", err)
	}
	if err := validateConvChannel(0, ConvChannelConfig{FrequencyHz: 447_100_000, Mode: "nfm", EncryptionKeys: keys}); err == nil {
		t.Error("analog channel must reject encryption_keys")
	}
	dup := append(keys, EncryptionKeyConfig{KeyID: 3, Algorithm: "scrambler", Key: "1"})
	if err := validateConvChannel(0, ConvChannelConfig{FrequencyHz: 447_100_000, Mode: "nxdn48", EncryptionKeys: dup}); err == nil {
		t.Error("duplicate key_id on one channel must be rejected")
	}
}

// TestEncryptionKeysTalkgroupScope (issue #1261): one key id may repeat
// across talkgroups — that is the whole point of the talkgroup field — but
// the same (key id, talkgroup) twice is still a duplicate, on a trunking
// system and on a scan-list channel, and the field round-trips from YAML.
func TestEncryptionKeysTalkgroupScope(t *testing.T) {
	sys := func(keys ...EncryptionKeyConfig) Config {
		return Config{Trunking: TrunkingConfig{Systems: []SystemConfig{{Name: "x", Protocol: "nxdn", ControlChannels: []uint32{453_775_000}, EncryptionKeys: keys}}}}
	}
	tg21 := EncryptionKeyConfig{KeyID: 0, Talkgroup: 21, Algorithm: "scrambler", Key: "12345"}
	tg10 := EncryptionKeyConfig{KeyID: 0, Talkgroup: 10, Algorithm: "scrambler", Key: "22122"}
	any0 := EncryptionKeyConfig{KeyID: 0, Algorithm: "scrambler", Key: "1"}
	if err := sys(tg21, tg10, any0).Validate(); err != nil {
		t.Fatalf("same key_id on different talkgroups must be accepted: %v", err)
	}
	if err := sys(tg21, tg21).Validate(); err == nil || !strings.Contains(err.Error(), "talkgroup 21") {
		t.Fatalf("the same key_id / talkgroup twice must be rejected, naming the talkgroup: %v", err)
	}
	if err := validateConvChannel(0, ConvChannelConfig{FrequencyHz: 447_100_000, Mode: "nxdn", EncryptionKeys: []EncryptionKeyConfig{tg21, tg10}}); err != nil {
		t.Fatalf("scan-list channel: same key_id on different talkgroups must be accepted: %v", err)
	}
	if err := validateConvChannel(0, ConvChannelConfig{FrequencyHz: 447_100_000, Mode: "nxdn", EncryptionKeys: []EncryptionKeyConfig{tg21, tg21}}); err == nil {
		t.Fatal("scan-list channel: the same key_id / talkgroup twice must be rejected")
	}

	var k EncryptionKeyConfig
	if err := yaml.Unmarshal([]byte("key_id: 0\ntalkgroup: 21\nalgorithm: scrambler\nkey: \"12345\"\n"), &k); err != nil {
		t.Fatal(err)
	}
	if k.Talkgroup != 21 || k.Scope() != (EncryptionKeyScope{KeyID: 0, Talkgroup: 21}) {
		t.Fatalf("parsed %+v", k)
	}
}

func TestValidateGainElements(t *testing.T) {
	for _, c := range []struct {
		elements map[string]int
		wantErr  bool
	}{
		{nil, false},
		{map[string]int{"LNA": 15, "MIX": 0, "VGA": 5}, false},
		{map[string]int{"VGA": -1}, true},
		{map[string]int{"VGA": 16}, true},
		{map[string]int{" ": 3}, true},
	} {
		err := validateGainElements(0, c.elements)
		if (err != nil) != c.wantErr {
			t.Errorf("validateGainElements(%v) = %v, wantErr %v", c.elements, err, c.wantErr)
		}
	}
	cfg := Config{SDR: SDRConfig{Devices: []DeviceConfig{{Serial: "A", Role: "control", GainElements: map[string]int{"VGA": 99}}}}}
	found := false
	for _, err := range cfg.validateSDR() {
		found = found || strings.Contains(err.Error(), "gain_elements")
	}
	if !found {
		t.Error("validateSDR accepted gain_elements VGA 99")
	}
}
