package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// trunking.systems[].scan_mode (issue #1476) takes the two values of
// scanner.scan_mode, or is left out. Adapted from the reporter's test
// (@mmiller7).
func TestValidateSystemScanMode(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		wantErr bool
	}{
		{"left out", "", false},
		{"all", "all", false},
		{"list", "list", false},
		{"capitalised", "All", true},
		{"unknown word", "off", true},
		{"number", "1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			cfg.Trunking.Systems = []SystemConfig{
				{Name: "First", Protocol: "p25", ControlChannels: []uint32{851_012_500}},
				{Name: "Second", Protocol: "p25", ControlChannels: []uint32{852_012_500}, ScanMode: tc.mode},
			}
			errs := cfg.ValidateSection("trunking")
			if !tc.wantErr {
				if len(errs) != 0 {
					t.Fatalf("scan_mode %q rejected: %v", tc.mode, errs)
				}
				return
			}
			if len(errs) == 0 {
				t.Fatalf("scan_mode %q accepted", tc.mode)
			}
			// The message names the system's position, the key and the
			// value, and says what is accepted.
			msg := errs[0].Error()
			for _, want := range []string{"trunking.systems[1].scan_mode", `"` + tc.mode + `"`, `"all" or "list"`} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not contain %q", msg, want)
				}
			}
		})
	}
}

// The key loads from YAML into the system it is written under, and is not
// reported as a key nothing reads.
func TestLoadSystemScanMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	const yaml = `
scanner:
  scan_mode: list
trunking:
  systems:
    - name: Curated
      protocol: p25
      control_channels: [851_012_500]
      scan_mode: list
    - name: Everything
      protocol: p25
      control_channels: [769_606_250]
      scan_mode: all
    - name: Default
      protocol: p25
      control_channels: [774_181_250]
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"list", "all", ""}
	if len(cfg.Trunking.Systems) != len(want) {
		t.Fatalf("loaded %d systems, want %d", len(cfg.Trunking.Systems), len(want))
	}
	for i, w := range want {
		if got := cfg.Trunking.Systems[i].ScanMode; got != w {
			t.Errorf("systems[%d] (%s) scan_mode = %q, want %q", i, cfg.Trunking.Systems[i].Name, got, w)
		}
	}
	if cfg.Scanner.ScanMode != "list" {
		t.Errorf("scanner.scan_mode = %q, want list", cfg.Scanner.ScanMode)
	}
	if unknown := UnknownKeys([]byte(yaml)); len(unknown) != 0 {
		t.Errorf("UnknownKeys reported %v for a config that uses only trunking.systems[].scan_mode", unknown)
	}
}
