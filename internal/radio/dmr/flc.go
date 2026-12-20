package dmr

import (
	"errors"
	"fmt"
)

// FLCO is the 6-bit Full Link Control Opcode field.
type FLCO uint8

// FLCO values per ETSI TS 102 361-2 §7.1.1 Table 7.1. Only the most
// commonly-seen voice-call opcodes are listed here; vendor extensions
// live behind FID != 0.
const (
	FLCOGroupVoiceUser  FLCO = 0x00 // Group voice channel user
	FLCOUnitToUnitVoice FLCO = 0x03 // Unit-to-Unit voice channel user
	FLCOTalkerAlias     FLCO = 0x04 // Talker alias header (block 0)
	FLCOTalkerAlias1    FLCO = 0x05 // Talker alias block 1
	FLCOTalkerAlias2    FLCO = 0x06 // Talker alias block 2
	FLCOTalkerAlias3    FLCO = 0x07 // Talker alias block 3
	FLCOGPS             FLCO = 0x08 // GPS info
	FLCOTerminator      FLCO = 0x30 // Terminator
)

// Motorola (FID 0x10) voice channel user LCs on Capacity Max (#1567). They
// have the 0x00 / 0x03 layout: SDRTrunk's LCOpcode names 0x10 "CAPMAX GROUP
// VOICE CHANNEL USER", 0x20 / 0x23 "RAS GROUP / UNIT-TO-UNIT VOICE CHANNEL
// USER" and parses all three like the standard ones; dsd-fme's dmr_flco.c
// treats 0x03 / 0x13 / 0x23 as private calls and the rest as group calls.
// A FID 0x00 LC with these opcodes is not a voice user.
const (
	FIDMotorola               uint8 = 0x10
	FLCOCapMaxGroupVoice      FLCO  = 0x10
	FLCOCapMaxUnitToUnitVoice FLCO  = 0x13
	FLCORASGroupVoice         FLCO  = 0x20
	FLCORASUnitToUnitVoice    FLCO  = 0x23
)

// isGroupVoiceUser reports whether the LC is a group voice channel user:
// the standard opcode, or a Motorola Capacity Max one.
func (f FLC) isGroupVoiceUser() bool {
	if f.FLCO == FLCOGroupVoiceUser {
		return true
	}
	return f.FID == FIDMotorola && (f.FLCO == FLCOCapMaxGroupVoice || f.FLCO == FLCORASGroupVoice)
}

// isUnitToUnitVoice reports whether the LC is a unit-to-unit voice channel
// user: the standard opcode, or a Motorola Capacity Max one.
func (f FLC) isUnitToUnitVoice() bool {
	if f.FLCO == FLCOUnitToUnitVoice {
		return true
	}
	return f.FID == FIDMotorola && (f.FLCO == FLCOCapMaxUnitToUnitVoice || f.FLCO == FLCORASUnitToUnitVoice)
}

func (o FLCO) String() string {
	switch o {
	case FLCOGroupVoiceUser:
		return "GroupVoiceChannelUser"
	case FLCOUnitToUnitVoice:
		return "UnitToUnitVoiceChannelUser"
	case FLCOTalkerAlias:
		return "TalkerAliasHeader"
	case FLCOTalkerAlias1:
		return "TalkerAliasBlock1"
	case FLCOTalkerAlias2:
		return "TalkerAliasBlock2"
	case FLCOTalkerAlias3:
		return "TalkerAliasBlock3"
	case FLCOGPS:
		return "GPSInfo"
	case FLCOTerminator:
		return "Terminator"
	default:
		return fmt.Sprintf("FLCO(%02X)", uint8(o))
	}
}

// FLC is a parsed 72-bit Full Link Control PDU. The Voice LC Header
// burst (DataType 0x1) and the Terminator with LC burst (DataType
// 0x2) both carry an FLC followed by a 24-bit RS(12,9) parity trailer
// inside the BPTC(196,96) info block.
//
// Layout per ETSI TS 102 361-2 §7.1 (9 octets / 72 bits):
//
//	octet 0 : PF(1) | Reserved(1) | FLCO(6)
//	octet 1 : FID
//	octet 2 : ServiceOptions
//	octet 3-5 : Destination address (24-bit; group address for
//	            FLCOGroupVoiceUser, subscriber for FLCOUnitToUnitVoice)
//	octet 6-8 : Source address (24-bit subscriber)
type FLC struct {
	PF             bool
	FLCO           FLCO
	FID            uint8
	ServiceOptions uint8
	DstAddr        uint32 // 24-bit
	SrcAddr        uint32 // 24-bit
}

// ErrFLCLength is returned by ParseFLC when the supplied buffer is
// shorter than the 9 FLC octets.
var ErrFLCLength = errors.New("dmr: FLC requires 9 octets")

// ParseFLC decodes the leading 9 octets of a BPTC(196,96)-recovered
// info block as a Full Link Control PDU. The remaining 3 octets carry
// the RS(12,9) parity trailer; verifying it is intentionally
// out-of-scope for this pass — the BPTC layer already supplies error
// correction over the same bits, and adding RS(12,9) over hexadecimal
// symbols is a separate, self-contained piece of work.
func ParseFLC(info []byte) (FLC, error) {
	if len(info) < 9 {
		return FLC{}, fmt.Errorf("%w, got %d", ErrFLCLength, len(info))
	}
	return FLC{
		PF:             info[0]&0x80 != 0,
		FLCO:           FLCO(info[0] & 0x3F),
		FID:            info[1],
		ServiceOptions: info[2],
		DstAddr:        uint32(info[3])<<16 | uint32(info[4])<<8 | uint32(info[5]),
		SrcAddr:        uint32(info[6])<<16 | uint32(info[7])<<8 | uint32(info[8]),
	}, nil
}

// AssembleFLC packs an FLC into 9 octets (the data-symbol portion of
// the 12-octet RS(12,9) frame). RS parity is not generated here;
// callers building synthetic streams concatenate three zero octets to
// reach the 12-byte info block expected by BPTC encode.
func AssembleFLC(f FLC) []byte {
	out := make([]byte, 9)
	out[0] = byte(f.FLCO) & 0x3F
	if f.PF {
		out[0] |= 0x80
	}
	out[1] = f.FID
	out[2] = f.ServiceOptions
	out[3] = byte(f.DstAddr >> 16)
	out[4] = byte(f.DstAddr >> 8)
	out[5] = byte(f.DstAddr)
	out[6] = byte(f.SrcAddr >> 16)
	out[7] = byte(f.SrcAddr >> 8)
	out[8] = byte(f.SrcAddr)
	return out
}

// GroupVoiceChannelUser is the structured shape of an FLC whose FLCO
// is FLCOGroupVoiceUser. Mirrors the EDACS / P25 voice-grant accessor
// pattern: pure data, no parsing side-effects.
type GroupVoiceChannelUser struct {
	GroupAddress uint32 // 24-bit
	SourceID     uint32 // 24-bit
	Encrypted    bool
	Emergency    bool
	Priority     uint8 // ServiceOptions bits 2..0 (§7.2.1 Table 7.13)
}

// AsGroupVoiceUser decodes the FLC into the typed group-voice payload
// when its FLCO matches (the standard 0x00, or a Motorola Capacity Max
// opcode under FID 0x10); otherwise (zero, false). ServiceOptions bit 7
// is the emergency flag and bit 6 is the privacy/encrypted flag, per
// §7.2.1 Table 7.13.
func (f FLC) AsGroupVoiceUser() (GroupVoiceChannelUser, bool) {
	if !f.isGroupVoiceUser() {
		return GroupVoiceChannelUser{}, false
	}
	return GroupVoiceChannelUser{
		GroupAddress: f.DstAddr,
		SourceID:     f.SrcAddr,
		Emergency:    f.ServiceOptions&0x80 != 0,
		Encrypted:    f.ServiceOptions&0x40 != 0,
		Priority:     f.ServiceOptions & 0x07,
	}, true
}

// UnitToUnitVoiceChannelUser is the structured shape of an FLC whose FLCO
// is FLCOUnitToUnitVoice — a private (unit-to-unit) call. DestinationID is
// the called subscriber's 24-bit ID, not a talkgroup.
type UnitToUnitVoiceChannelUser struct {
	DestinationID uint32 // 24-bit called subscriber
	SourceID      uint32 // 24-bit calling subscriber
	Encrypted     bool
	Emergency     bool
	Priority      uint8 // ServiceOptions bits 2..0 (§7.2.1 Table 7.13)
}

// AsUnitToUnitVoice decodes the FLC into the typed private-voice payload
// when its FLCO matches; otherwise (zero, false). ServiceOptions bits are
// the same emergency/privacy layout as the group-voice LC (§7.2.1
// Table 7.13); the only difference is the destination is a subscriber, not
// a talkgroup.
func (f FLC) AsUnitToUnitVoice() (UnitToUnitVoiceChannelUser, bool) {
	if !f.isUnitToUnitVoice() {
		return UnitToUnitVoiceChannelUser{}, false
	}
	return UnitToUnitVoiceChannelUser{
		DestinationID: f.DstAddr,
		SourceID:      f.SrcAddr,
		Emergency:     f.ServiceOptions&0x80 != 0,
		Encrypted:     f.ServiceOptions&0x40 != 0,
		Priority:      f.ServiceOptions & 0x07,
	}, true
}
