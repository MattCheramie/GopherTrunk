package main

import (
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
)

// TestIgnoredSettingWarningsNameTheSystem: a trunking system that sets one
// of the old P25 Phase 2 channel-coding keys gets one start-up / reload
// warning that names the system and the key and says it can be removed; a
// config that sets none is silent.
func TestIgnoredSettingWarningsNameTheSystem(t *testing.T) {
	cfg := config.Default()
	cfg.Trunking.Systems = []config.SystemConfig{
		{Name: "Metro", Protocol: "p25", P25Phase2RSMode: "correct"},
		{Name: "Quiet", Protocol: "p25"},
	}
	got := ignoredSettingWarnings(cfg)
	if len(got) != 1 {
		t.Fatalf("warnings = %q, want one", got)
	}
	for _, part := range []string{"config: ", `"Metro"`, "p25_phase2_rs_mode", "ignored", "can be removed"} {
		if !strings.Contains(got[0], part) {
			t.Errorf("warning %q does not mention %q", got[0], part)
		}
	}
	if w := ignoredSettingWarnings(config.Default()); len(w) != 0 {
		t.Errorf("default config warned: %q", w)
	}
}
