package motorola

import "testing"

// Frequencies cross-checked against trunk-recorder
// SmartnetParser::get_freq (800 standard/rebanded/splinter, 900).
func TestBandPlan800Standard(t *testing.T) {
	plan, ok := ParseBandPlan("")
	if !ok || plan.Name() != "800_standard" {
		t.Fatalf("default plan = %s, ok=%v", plan.Name(), ok)
	}
	cases := []struct {
		ch   uint16
		want uint32
	}{
		{0x000, 851_012_500},
		// Issue #1143 reporter's control channel.
		{0x08E, 854_562_500},
		{0x2CF, 868_987_500}, // 851.0125 + 0.025*719, top of the low segment
		{0x2D0, 866_000_000},
		{0x2F7, 866_975_000},
		{0x32F, 867_000_000},
		{0x3BE, 868_975_000},
		{0x3C1, 867_425_000},
	}
	for _, c := range cases {
		got, ok := plan.Frequency(c.ch)
		if !ok {
			t.Errorf("Frequency(%#x) not a channel", c.ch)
			continue
		}
		if got != c.want {
			t.Errorf("Frequency(%#x) = %d, want %d", c.ch, got, c.want)
		}
	}
	for _, ch := range []uint16{0x2F8, 0x308, 0x30B, 0x320, 0x3FF} {
		if plan.IsChannel(ch) {
			t.Errorf("IsChannel(%#x) = true; command values must not read as channels", ch)
		}
	}
}

func TestBandPlan800Rebanded(t *testing.T) {
	plan, _ := ParseBandPlan("800_rebanded")
	if hz, ok := plan.Frequency(0x000); !ok || hz != 851_012_500 {
		t.Errorf("rebanded ch 0 = %d, %v", hz, ok)
	}
	if hz, ok := plan.Frequency(0x1B8); !ok || hz != 851_025_000 {
		t.Errorf("rebanded ch 0x1B8 = %d, %v; want 851025000", hz, ok)
	}
	if plan.IsChannel(0x230) {
		t.Error("rebanded 0x230 should not be a channel")
	}
	if hz, ok := plan.Frequency(0x2D0); !ok || hz != 866_000_000 {
		t.Errorf("rebanded shared segment 0x2D0 = %d, %v", hz, ok)
	}
}

func TestBandPlan800Splinter(t *testing.T) {
	plan, _ := ParseBandPlan("800_splinter")
	if hz, ok := plan.Frequency(0x000); !ok || hz != 851_000_000 {
		t.Errorf("splinter ch 0 = %d, %v; want 851000000", hz, ok)
	}
	if hz, ok := plan.Frequency(0x258); !ok || hz != 866_012_500 {
		t.Errorf("splinter ch 0x258 = %d, %v; want 866012500", hz, ok)
	}
}

func TestBandPlan900(t *testing.T) {
	plan, ok := ParseBandPlan("900")
	if !ok {
		t.Fatal("900 plan not recognised")
	}
	if hz, ok := plan.Frequency(0x000); !ok || hz != 935_012_500 {
		t.Errorf("900 ch 0 = %d, %v", hz, ok)
	}
	if hz, ok := plan.Frequency(0x1DE); !ok || hz != 935_012_500+12_500*0x1DE {
		t.Errorf("900 ch 0x1DE = %d, %v", hz, ok)
	}
	if plan.IsChannel(0x1DF) {
		t.Error("900 plan 0x1DF should not be a channel")
	}
}

func TestParseBandPlanUnknownFallsBack(t *testing.T) {
	plan, ok := ParseBandPlan("gibberish")
	if ok {
		t.Error("unknown plan name reported ok")
	}
	if plan.Name() != "800_standard" {
		t.Errorf("fallback plan = %s", plan.Name())
	}
}

func TestIsCustomBandPlan(t *testing.T) {
	for _, s := range []string{"custom", "obt", "400", "400_custom", "vhf", "uhf", "VHF/UHF", " Custom "} {
		if !IsCustomBandPlan(s) {
			t.Errorf("IsCustomBandPlan(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "800", "800_standard", "900", "800_splinter"} {
		if IsCustomBandPlan(s) {
			t.Errorf("IsCustomBandPlan(%q) = true; a built-in plan must not read as custom", s)
		}
	}
}

// Frequencies cross-checked against trunk-recorder SmartnetParser::get_freq for
// the OBT (VHF/UHF) branch: freq = bp_base + bp_spacing × (chan − bp_base_offset).
func TestCustomBandPlanUHF(t *testing.T) {
	// A 450 MHz UHF system: base channel 380 at 450.000 MHz, 12.5 kHz steps,
	// top channel at 451.000 MHz (so 80 channels above the base = channel 460).
	plan, err := NewCustomBandPlan(CustomBandPlanParams{
		BaseHz:    450_000_000,
		HighHz:    451_000_000,
		SpacingHz: 12_500,
		Offset:    380,
	})
	if err != nil {
		t.Fatalf("NewCustomBandPlan: %v", err)
	}
	if plan.Name() != "custom" {
		t.Errorf("Name = %q, want custom", plan.Name())
	}
	cases := []struct {
		ch   uint16
		want uint32
	}{
		{380, 450_000_000}, // base
		{381, 450_012_500}, // base + one step
		{400, 450_250_000}, // base + 20 steps
		{460, 451_000_000}, // top channel, inclusive
	}
	for _, c := range cases {
		got, ok := plan.Frequency(c.ch)
		if !ok {
			t.Errorf("Frequency(%d) not a channel", c.ch)
			continue
		}
		if got != c.want {
			t.Errorf("Frequency(%d) = %d, want %d", c.ch, got, c.want)
		}
	}
	// Below the base offset and above the top channel are NOT channels — this
	// is the discriminator the OSW state machine relies on (a command value
	// outside the plan must never read as a grant).
	for _, ch := range []uint16{0, 379, 461, 0x2F8 /* idle */, 0x308 /* first-normal */} {
		if plan.IsChannel(ch) {
			t.Errorf("IsChannel(%d) = true; outside the custom plan must not read as a channel", ch)
		}
	}
}

// A VHF (136–174 MHz) system numbering channels from 1.
func TestCustomBandPlanVHF(t *testing.T) {
	plan, err := NewCustomBandPlan(CustomBandPlanParams{
		BaseHz:    154_000_000,
		HighHz:    154_500_000,
		SpacingHz: 25_000,
		Offset:    1,
	})
	if err != nil {
		t.Fatalf("NewCustomBandPlan: %v", err)
	}
	if hz, ok := plan.Frequency(1); !ok || hz != 154_000_000 {
		t.Errorf("Frequency(1) = %d, %v; want 154000000", hz, ok)
	}
	if hz, ok := plan.Frequency(2); !ok || hz != 154_025_000 {
		t.Errorf("Frequency(2) = %d, %v; want 154025000", hz, ok)
	}
	if plan.IsChannel(0) {
		t.Error("channel 0 is below Offset=1 and must not be a channel")
	}
}

func TestNewCustomBandPlanRejectsBadParams(t *testing.T) {
	cases := []struct {
		name string
		p    CustomBandPlanParams
	}{
		{"zero spacing", CustomBandPlanParams{BaseHz: 450_000_000, HighHz: 451_000_000, SpacingHz: 0, Offset: 380}},
		{"zero base", CustomBandPlanParams{BaseHz: 0, HighHz: 451_000_000, SpacingHz: 12_500, Offset: 380}},
		{"high below base", CustomBandPlanParams{BaseHz: 451_000_000, HighHz: 450_000_000, SpacingHz: 12_500, Offset: 380}},
		// 380 + (470-450MHz)/6.25kHz = 380 + 3200 channels overflows the 10-bit space.
		{"range overflows 10-bit channel space", CustomBandPlanParams{BaseHz: 450_000_000, HighHz: 470_000_000, SpacingHz: 6_250, Offset: 380}},
	}
	for _, c := range cases {
		if _, err := NewCustomBandPlan(c.p); err == nil {
			t.Errorf("%s: expected an error, got nil", c.name)
		}
	}
}
