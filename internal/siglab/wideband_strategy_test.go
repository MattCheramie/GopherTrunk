package siglab

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
)

// tuner_strategy ols builds the overlap-save bank when the rates fit and
// the DDC when they do not (the engine's rule); auto never picks it.
func TestNewBankStrategies(t *testing.T) {
	cases := []struct {
		strategy string
		taps     int
		inRate   float64
		wantTag  string
	}{
		{"ols", 2, 2_400_000, "ols(overlap-save)"},
		{"ols", 20, 2_400_000, "ols(overlap-save)"},
		{"ols", 2, 2_400_200, "ddc(overlap-save-fallback)"},
		{"", 2, 2_400_000, "ddc"},
		{"auto", 20, 2_400_000, "polyphase"},
		{"ddc", 20, 2_400_000, "ddc"},
		{"polyphase", 2, 2_400_000, "polyphase"},
	}
	for _, c := range cases {
		b, tag := newBank(c.strategy, c.taps, c.inRate, wbDefaultChannelRateHz, wbDefaultGuardFrac)
		if tag != c.wantTag {
			t.Errorf("newBank(%q, %d taps, %.0f) tag %q, want %q", c.strategy, c.taps, c.inRate, tag, c.wantTag)
		}
		_, isOLS := b.(*tuner.OverlapSaveBank)
		if isOLS != (c.wantTag == "ols(overlap-save)") {
			t.Errorf("newBank(%q, %.0f) built %T", c.strategy, c.inRate, b)
		}
	}
}
