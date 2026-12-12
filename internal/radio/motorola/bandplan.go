package motorola

import (
	"fmt"
	"strings"
)

// BandPlan maps a SmartNet 10-bit channel number (an OSW.Command
// value that falls inside the plan) to its downlink frequency, and
// classifies which command values ARE channel numbers — the load-
// bearing discriminator of the whole OSW state machine, since a
// SmartNet grant is just "group address + channel number" with no
// explicit opcode.
//
// Formulas ported from trunk-recorder's SmartnetParser::get_freq /
// is_chan (which mirror the long-standing gr-smartnet / mottrunk.txt
// tables). All arithmetic is integer Hz.
type BandPlan interface {
	// Frequency returns the downlink frequency for a channel
	// number, or ok=false when the value is not a channel in this
	// plan.
	Frequency(ch uint16) (uint32, bool)
	// IsChannel reports whether the command value is a voice/control
	// channel number in this plan.
	IsChannel(ch uint16) bool
	// Name returns the config-facing plan name.
	Name() string
}

// ParseBandPlan maps the `motorola_band_plan` config string to a
// BandPlan. Empty selects the 800 MHz standard (domestic) plan —
// by far the most common SmartNet deployment. ok=false flags an
// unrecognised name (the caller warn-logs and falls back to the
// default).
func ParseBandPlan(s string) (BandPlan, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "800", "800_standard", "800_domestic":
		return plan800{name: "800_standard"}, true
	case "800_reband", "800_rebanded":
		return plan800{name: "800_rebanded", rebanded: true}, true
	case "800_splinter":
		return plan800{name: "800_splinter", splinter: true}, true
	case "900":
		return plan900{}, true
	default:
		return plan800{name: "800_standard"}, false
	}
}

// IsCustomBandPlan reports whether a motorola_band_plan value selects the
// operator-supplied VHF/UHF (OBT — "Other Band Trunking") custom plan rather
// than one of the built-in 800/900 MHz tables. SmartNet / SmartZone on VHF
// (136–174 MHz) and UHF (380–512 MHz) has no fixed channel-number → frequency
// formula: each system defines its own base frequency, channel spacing and
// base-channel offset, so the operator must supply them (motorola_custom_band_plan).
// All these spellings map to the same custom plan; "400_custom" / "400" are
// trunk-recorder's own names, so an operator can copy a RadioReference entry
// verbatim.
func IsCustomBandPlan(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "custom", "obt", "400", "400_custom", "vhf", "uhf", "vhf_uhf", "vhfuhf", "vhf/uhf":
		return true
	}
	return false
}

// CustomBandPlanParams describe a VHF/UHF (OBT) SmartNet band plan, as
// RadioReference publishes them and trunk-recorder's SmartnetParser consumes
// them. A channel number ch resolves to BaseHz + SpacingHz × (ch − Offset),
// valid for Offset ≤ ch ≤ Offset + (HighHz − BaseHz)/SpacingHz.
type CustomBandPlanParams struct {
	// BaseHz is the downlink frequency of the base channel (the channel
	// numbered Offset).
	BaseHz uint32
	// HighHz is the downlink frequency of the HIGHEST channel in the plan,
	// inclusive. It bounds which command values read as channel numbers —
	// load-bearing, because a SmartNet grant is just "group + channel" with
	// no opcode, so an over-wide range makes control commands decode as bogus
	// grants.
	HighHz uint32
	// SpacingHz is the channel step (commonly 12_500 or 25_000).
	SpacingHz uint32
	// Offset is the channel number that maps to BaseHz (OBT systems rarely
	// number from 0; 380 is a common base offset).
	Offset uint16
}

// customPlan is a VHF/UHF (OBT) band plan built from CustomBandPlanParams.
// trunk-recorder SmartnetParser::get_freq computes the identical frequency
// (freq = bp_base + bp_spacing × (chan − bp_base_offset)); the valid-channel
// window is Offset ≤ ch ≤ highCh where highCh = Offset + (HighHz − BaseHz) /
// SpacingHz. (trunk-recorder's bound is the exclusive chan < high_cmd with
// high_cmd derived the same way; GopherTrunk treats HighHz as the top channel
// INCLUSIVE, so an operator who sets HighHz to the real top channel's downlink
// does not silently lose it — the one documented difference.)
type customPlan struct {
	baseHz    uint32
	spacingHz uint32
	offset    uint16
	highCh    uint16 // highest valid channel number, inclusive
}

// maxBandPlanChannel is the widest SmartNet channel number: Command is 10 bits
// (osw.go), so channel numbers run 0..0x3FF.
const maxBandPlanChannel = 0x3FF

// NewCustomBandPlan builds a VHF/UHF (OBT) BandPlan, validating the operator's
// parameters. It returns an error (never a silent default) so the connector can
// warn and fall back rather than resolve every grant to a wrong frequency.
func NewCustomBandPlan(p CustomBandPlanParams) (BandPlan, error) {
	if p.SpacingHz == 0 {
		return nil, fmt.Errorf("custom band plan: spacing_hz required (nonzero)")
	}
	if p.BaseHz == 0 {
		return nil, fmt.Errorf("custom band plan: base_hz required (nonzero)")
	}
	if p.HighHz < p.BaseHz {
		return nil, fmt.Errorf("custom band plan: high_hz (%d) must be ≥ base_hz (%d)", p.HighHz, p.BaseHz)
	}
	span := (p.HighHz - p.BaseHz) / p.SpacingHz
	highCh := uint32(p.Offset) + span
	if highCh > maxBandPlanChannel {
		return nil, fmt.Errorf("custom band plan: offset %d + %d channels exceeds the 10-bit SmartNet channel space (0x3FF); check spacing_hz/high_hz", p.Offset, span)
	}
	return customPlan{
		baseHz:    p.BaseHz,
		spacingHz: p.SpacingHz,
		offset:    p.Offset,
		highCh:    uint16(highCh),
	}, nil
}

func (customPlan) Name() string { return "custom" }

func (p customPlan) Frequency(ch uint16) (uint32, bool) {
	if ch < p.offset || ch > p.highCh {
		return 0, false
	}
	return p.baseHz + p.spacingHz*uint32(ch-p.offset), true
}

func (p customPlan) IsChannel(ch uint16) bool {
	_, ok := p.Frequency(ch)
	return ok
}

// plan800 covers the domestic 800 MHz plans: standard, rebanded and
// splinter. The 866–869 MHz segments are shared by all three.
type plan800 struct {
	name     string
	rebanded bool
	splinter bool
}

func (p plan800) Name() string { return p.name }

func (p plan800) Frequency(ch uint16) (uint32, bool) {
	const spacing = 25_000
	// Shared upper segments (all 800 MHz variants).
	switch {
	case ch >= 0x2D0 && ch <= 0x2F7:
		return 866_000_000 + spacing*uint32(ch-0x2D0), true
	case ch >= 0x32F && ch <= 0x33F:
		return 867_000_000 + spacing*uint32(ch-0x32F), true
	case ch >= 0x3C1 && ch <= 0x3FE:
		return 867_425_000 + spacing*uint32(ch-0x3C1), true
	case ch == 0x3BE:
		return 868_975_000, true
	}
	switch {
	case p.rebanded:
		if ch <= 0x1B7 {
			return 851_012_500 + spacing*uint32(ch), true
		}
		if ch >= 0x1B8 && ch <= 0x22F {
			return 851_025_000 + spacing*uint32(ch-0x1B8), true
		}
	case p.splinter:
		if ch <= 0x257 {
			return 851_000_000 + spacing*uint32(ch), true
		}
		if ch >= 0x258 && ch <= 0x2CF {
			return 866_012_500 + spacing*uint32(ch-0x258), true
		}
	default:
		if ch <= 0x2CF {
			return 851_012_500 + spacing*uint32(ch), true
		}
	}
	return 0, false
}

func (p plan800) IsChannel(ch uint16) bool {
	_, ok := p.Frequency(ch)
	return ok
}

// plan900 is the 900 MHz plan: 935.0125 MHz + 12.5 kHz × channel.
type plan900 struct{}

func (plan900) Name() string { return "900" }

func (plan900) Frequency(ch uint16) (uint32, bool) {
	if ch <= 0x1DE {
		return 935_012_500 + 12_500*uint32(ch), true
	}
	return 0, false
}

func (p plan900) IsChannel(ch uint16) bool {
	_, ok := p.Frequency(ch)
	return ok
}
