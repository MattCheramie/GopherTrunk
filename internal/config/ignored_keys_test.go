package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestIgnoredSettingWarningsNameEachSystemOnce: a system that sets any of
// the four old P25 Phase 2 channel-coding keys gets one warning naming the
// system and every key it sets; a system that sets none, or sets one to
// blanks, gets nothing.
func TestIgnoredSettingWarningsNameEachSystemOnce(t *testing.T) {
	cfg := Default()
	cfg.Trunking.Systems = []SystemConfig{
		{Name: "Clean"},
		{Name: "Metro", P25Phase2TrellisMode: "on", P25Phase2ScramblerMode: "probe"},
		{Name: "Blank", P25Phase2RSMode: "  "},
		{P25Phase2InterleaveMode: "off"},
	}
	got := IgnoredSettingWarnings(cfg)
	if len(got) != 2 {
		t.Fatalf("warnings = %q, want two", got)
	}
	for _, part := range []string{`trunking system "Metro"`, "p25_phase2_trellis_mode, p25_phase2_scrambler_mode", "are ignored", "can be removed"} {
		if !strings.Contains(got[0], part) {
			t.Errorf("warning %q does not mention %q", got[0], part)
		}
	}
	for _, part := range []string{"trunking.systems[3]", "p25_phase2_interleave_mode is ignored", "reads it"} {
		if !strings.Contains(got[1], part) {
			t.Errorf("warning %q does not mention %q", got[1], part)
		}
	}
	if w := IgnoredSettingWarnings(Default()); len(w) != 0 {
		t.Errorf("default config warned: %q", w)
	}
}

// TestIgnoredP25Phase2KeysStillLoad: the four keys are ignored, not
// unknown. A file that sets them loads, the strict unknown-key check stays
// quiet (so the operator gets the one ignored-setting warning, not a
// misleading "not a setting" one), and the key names reported match the
// YAML the operator wrote.
func TestIgnoredP25Phase2KeysStillLoad(t *testing.T) {
	doc := "trunking:\n  systems:\n    - name: s\n      protocol: p25\n      control_channels: [851000000]\n" +
		"      p25_phase2_trellis_mode: \"on\"\n      p25_phase2_rs_mode: correct\n" +
		"      p25_phase2_interleave_mode: \"off\"\n      p25_phase2_scrambler_mode: \"on\"\n"
	if k := UnknownKeys([]byte(doc)); len(k) != 0 {
		t.Fatalf("unknown keys %v, want none", k)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"p25_phase2_trellis_mode", "p25_phase2_rs_mode", "p25_phase2_interleave_mode", "p25_phase2_scrambler_mode"}
	if got := cfg.Trunking.Systems[0].IgnoredP25Phase2Keys(); !reflect.DeepEqual(got, want) {
		t.Errorf("IgnoredP25Phase2Keys = %q, want %q", got, want)
	}
}
