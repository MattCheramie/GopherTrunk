package phase2

import "encoding/binary"

// MAC message fixture encoders: each is the inverse of one of the MACPDU
// As* parsers, so a test can build a message without a capture. They
// are test scaffolding (GopherTrunk is receive-only).

// EncodeGroupAffiliationResponse builds the MAC PDU form of a Group
// Affiliation Response — the inverse of AsGroupAffiliationResponse.
func EncodeGroupAffiliationResponse(g GroupAffiliationResponse) MACPDU {
	p := make([]byte, 9)
	p[1] = g.Response & 0x03
	binary.BigEndian.PutUint16(p[2:4], g.AnnouncementGroup)
	binary.BigEndian.PutUint16(p[4:6], g.GroupAddress)
	p[6] = byte(g.TargetID >> 16)
	p[7] = byte(g.TargetID >> 8)
	p[8] = byte(g.TargetID)
	return MACPDU{Opcode: OpGroupAffiliationResponse, Payload: p}
}

// EncodeUnitRegistrationResponse builds the MAC PDU form of a Unit
// Registration Response — the inverse of AsUnitRegistrationResponse.
func EncodeUnitRegistrationResponse(u UnitRegistrationResponse) MACPDU {
	p := make([]byte, 9)
	p[1] = u.Response&0x03<<4 | byte(u.SystemID>>8)&0x0F
	p[2] = byte(u.SystemID)
	p[3] = byte(u.UnitID >> 16)
	p[4] = byte(u.UnitID >> 8)
	p[5] = byte(u.UnitID)
	p[6] = byte(u.SourceID >> 16)
	p[7] = byte(u.SourceID >> 8)
	p[8] = byte(u.SourceID)
	return MACPDU{Opcode: OpUnitRegistrationResponse, Payload: p}
}

// EncodeGroupVoiceChannelUser builds the MAC PDU form of a
// GROUP_VOICE_CHANNEL_USER broadcast — the inverse of
// MACPDU.AsGroupVoiceChannelUser. Pass extended=true to emit the
// 0x21 Extended opcode (otherwise 0x01 Abbreviated). The extended
// SUID fields (WACN/System/ID) are zero-padded; surface them when
// a follow-up needs them.
func EncodeGroupVoiceChannelUser(u GroupVoiceChannelUser, extended bool) MACPDU {
	op := OpGroupVoiceChannelUserAbbreviated
	if extended {
		op = OpGroupVoiceChannelUserExtended
	}
	payload := make([]byte, 6)
	payload[0] = u.ServiceOptions
	binary.BigEndian.PutUint16(payload[1:3], u.GroupAddress)
	payload[3] = byte(u.SourceID >> 16)
	payload[4] = byte(u.SourceID >> 8)
	payload[5] = byte(u.SourceID)
	return MACPDU{Opcode: op, Payload: payload}
}

// EncodeTalkerAliasFragment builds the MAC PDU form of a talker-alias
// fragment — the inverse of MACPDU.AsTalkerAliasFragment.
func EncodeTalkerAliasFragment(f TalkerAliasFragment) MACPDU {
	payload := make([]byte, 5+len(f.Data))
	payload[0] = byte(f.SourceID >> 16)
	payload[1] = byte(f.SourceID >> 8)
	payload[2] = byte(f.SourceID)
	payload[3] = f.BlockIndex
	payload[4] = f.BlockCount
	copy(payload[5:], f.Data)
	return MACPDU{Opcode: OpVendorTalkerAlias, MFID: MFIDMotorola, Payload: payload}
}
