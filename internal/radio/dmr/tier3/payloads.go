package tier3

import "encoding/binary"

// TVGrant (CSBKO 0x31) is the TalkGroup Voice Channel Grant per ETSI
// TS 102 361-4 §7.2. The channel-grant CSBKs share a common content
// layout that leads with the Logical Physical Channel Number, NOT with
// service options. Within the 8-octet payload (bits 16-79 of the CSBK,
// indexed here as payload bits 0-63):
//
//	payload bits 0-11  : LPCN (Logical Physical Channel Number, 12-bit)
//	payload bit  12    : Timeslot (0 = TS1, 1 = TS2) — the 13th bit of
//	                     the combined LPCN+TS "logical slot number"
//	payload bits 13-15 : status/flags (unused here)
//	octets 2-4         : Target/Group address (24-bit)
//	octets 5-7         : Source/subscriber address (24-bit)
//
// Cross-checked against the dsd-neo reference decoder (dmr_csbk_parse.c):
// LPCN at bit 16, target at bit 32, source at bit 56 of the full CSBK.
// The earlier layout read "LCN" from octet 7 — which is actually the low
// byte of the 24-bit source address — so the decoded LCN changed with
// every transmitting radio (issue #639).
//
// The LCN feeds a per-system band-plan resolver to recover the
// downlink frequency the engine retunes a Voice device to.
type TVGrant struct {
	GroupAddress uint32 // 24-bit
	SourceID     uint32 // 24-bit
	LCN          uint16 // 12-bit logical physical channel number
	Timeslot     uint8  // 0 = TS1, 1 = TS2
}

func ParseTVGrant(p [8]byte) TVGrant {
	return TVGrant{
		LCN:          uint16(p[0])<<4 | uint16(p[1])>>4,
		Timeslot:     (p[1] >> 3) & 0x01,
		GroupAddress: uint32(p[2])<<16 | uint32(p[3])<<8 | uint32(p[4]),
		SourceID:     uint32(p[5])<<16 | uint32(p[6])<<8 | uint32(p[7]),
	}
}

// PVGrant (CSBKO 0x30) is the Private Voice Channel Grant. Layout
// matches TVGrant but the destination address is a subscriber rather
// than a talkgroup. The same LPCN + Timeslot encoding applies.
type PVGrant struct {
	DestinationID uint32 // 24-bit
	SourceID      uint32 // 24-bit
	LCN           uint16
	Timeslot      uint8
}

func ParsePVGrant(p [8]byte) PVGrant {
	return PVGrant{
		LCN:           uint16(p[0])<<4 | uint16(p[1])>>4,
		Timeslot:      (p[1] >> 3) & 0x01,
		DestinationID: uint32(p[2])<<16 | uint32(p[3])<<8 | uint32(p[4]),
		SourceID:      uint32(p[5])<<16 | uint32(p[6])<<8 | uint32(p[7]),
	}
}

// Aloha (CSBKO 0x19, C_ALOHA) is the TSCC's periodic beacon. Field
// positions follow ETSI TS 102 361-4 Table 7.19. Counting the CSBK's bits
// from 0 (LB), the eight payload octets are bits 16..79:
//
//	16     Reserved
//	17     TSCCAS
//	18     Site Timeslot Synchronization
//	19-21  Version
//	22     Offset
//	23     Active_Connection
//	24-28  Mask
//	29-30  Service Function
//	31-34  NRand_Wait
//	35     Reg
//	36-39  Backoff
//	40-55  System Identity Code
//	56-79  MS Address
//
// SystemID is the 16-bit System Identity Code as sent (model, network,
// site and PAR are not split out here). The CC state machine uses it as
// the lock key, so it must not include Reg or Backoff, which change with
// load.
type Aloha struct {
	TSCCAS           bool   // this TSCC supports a TSCCAS
	SiteTSSync       bool   // TSCC and payload channels are timeslot synchronized
	Version          uint8  // 3 bits, document version control
	OffsetTiming     bool   // false = aligned timing, true = offset timing
	ActiveConnection bool   // the TS has a connection with the network
	Mask             uint8  // 5 bits
	ServiceFunction  uint8  // 2 bits
	NRandWait        uint8  // 4 bits
	Reg              bool   // MS must register before becoming active
	Backoff          uint8  // 4 bits, backoff number
	SystemID         uint16 // System Identity Code
	MSAddress        uint32 // 24-bit MS individual address
}

func ParseAloha(p [8]byte) Aloha {
	return Aloha{
		TSCCAS:           p[0]&0x40 != 0,
		SiteTSSync:       p[0]&0x20 != 0,
		Version:          (p[0] >> 2) & 0x07,
		OffsetTiming:     p[0]&0x02 != 0,
		ActiveConnection: p[0]&0x01 != 0,
		Mask:             p[1] >> 3,
		ServiceFunction:  (p[1] >> 1) & 0x03,
		NRandWait:        (p[1]&0x01)<<3 | p[2]>>5,
		Reg:              p[2]&0x10 != 0,
		Backoff:          p[2] & 0x0F,
		SystemID:         binary.BigEndian.Uint16(p[3:5]),
		MSAddress:        uint32(p[5])<<16 | uint32(p[6])<<8 | uint32(p[7]),
	}
}

// Payload is ParseAloha's inverse: the eight C_ALOHA payload octets for
// a. It exists for the synthetic fixtures; the parser is pinned by a real
// off-air block, not by a round trip through this.
func (a Aloha) Payload() [8]byte {
	var p [8]byte
	b := func(v bool, mask byte) byte {
		if v {
			return mask
		}
		return 0
	}
	p[0] = b(a.TSCCAS, 0x40) | b(a.SiteTSSync, 0x20) | (a.Version&0x07)<<2 |
		b(a.OffsetTiming, 0x02) | b(a.ActiveConnection, 0x01)
	p[1] = (a.Mask&0x1F)<<3 | (a.ServiceFunction&0x03)<<1 | (a.NRandWait>>3)&0x01
	p[2] = (a.NRandWait&0x07)<<5 | b(a.Reg, 0x10) | a.Backoff&0x0F
	binary.BigEndian.PutUint16(p[3:5], a.SystemID)
	p[5], p[6], p[7] = byte(a.MSAddress>>16), byte(a.MSAddress>>8), byte(a.MSAddress)
	return p
}

// Broadcast announcement sub-types carried inside C_BCAST (CSBKO 0x28,
// OpBcast). The 5-bit anncd_type occupies the top of the first payload
// octet — ETSI TS 102 361-4 §7.2.x / IanWraith DMRDecode. Validated
// against real off-air C_BCAST bursts: Gen_Site_Params (7) decodes from
// payload[0]=0x3A, CallTimer_Parms (1) from payload[0]=0x0F.
const (
	AnncWDTSCC         uint8 = 0 // announce / withdraw TSCC
	AnncCallTimerParms uint8 = 1 // specify call-timer parameters
	AnncVoteNow        uint8 = 2 // vote-now advice
	AnncLocalTime      uint8 = 3 // broadcast local time
	AnncMassReg        uint8 = 4 // mass registration
	AnncChanFreq       uint8 = 5 // logical-channel / frequency relationship
	AnncAdjacentSite   uint8 = 6 // adjacent-site information
	AnncGenSiteParms   uint8 = 7 // general site parameters
)

// BroadcastAnnouncement is a parsed C_BCAST CSBK. Type selects how the
// remaining octets are interpreted; Payload retains the full 8-octet
// broadcast payload so type-specific helpers can re-read it.
type BroadcastAnnouncement struct {
	Type    uint8
	Payload [8]byte
}

// ParseBroadcast extracts the anncd_type from a C_BCAST payload.
func ParseBroadcast(p [8]byte) BroadcastAnnouncement {
	return BroadcastAnnouncement{Type: p[0] >> 3, Payload: p}
}

// C_BCAST field positions, ETSI TS 102 361-4 Table 7.20. Counting the
// CSBK's bits from 0 (LB), the eight payload octets are bits 16..79:
//
//	16-20  Announcement_type
//	21-34  Broadcast Parms 1 (14 bits)
//	35     Reg
//	36-39  Backoff
//	40-55  System Identity Code (of the TSCC sending the broadcast)
//	56-79  Broadcast Parms 2 (24 bits)
//
// The helpers below read the fields every announcement type shares.

func bcastReg(p [8]byte) bool       { return p[2]&0x10 != 0 }
func bcastBackoff(p [8]byte) uint8  { return p[2] & 0x0F }
func bcastSysCode(p [8]byte) uint16 { return binary.BigEndian.Uint16(p[3:5]) }
func bcastParms1(p [8]byte) uint16 {
	return uint16(p[0]&0x07)<<11 | uint16(p[1])<<3 | uint16(p[2])>>5
}

// AdjacentSiteStatus is a C_BCAST Adjacent_Site announcement
// (Announcement_type 6), Table 7.79. Broadcast Parms 1 is the adjacent
// TSCC's System Identity Code without its two least significant bits (the
// PAR field), so NeighborSystemIdentity is a 14-bit value. Broadcast
// Parms 2 carries the active-connection flags, two priorities and CH_ADJ,
// the adjacent site's 12-bit logical physical channel number. The message
// has no color code and no separate site number.
type AdjacentSiteStatus struct {
	NeighborSystemIdentity uint16 // top 14 bits of the adjacent TSCC's System Identity Code
	Reg                    bool
	Backoff                uint8
	SystemIdentityCode     uint16 // the sending TSCC's own System Identity Code
	ActiveConnectionValid  bool   // Active_Connection below is meaningful
	ActiveConnection       bool
	ConfirmedPriority      uint8 // 3 bits, confirmed channel priority
	AdjacentPriority       uint8 // 3 bits, adjacent channel priority
	LCN                    uint16
}

// ParseAdjacentSite decodes an Adjacent_Site C_BCAST payload.
func ParseAdjacentSite(p [8]byte) AdjacentSiteStatus {
	return AdjacentSiteStatus{
		NeighborSystemIdentity: bcastParms1(p),
		Reg:                    bcastReg(p),
		Backoff:                bcastBackoff(p),
		SystemIdentityCode:     bcastSysCode(p),
		ActiveConnectionValid:  p[5]&0x80 != 0,
		ActiveConnection:       p[5]&0x40 != 0,
		ConfirmedPriority:      (p[5] >> 3) & 0x07,
		AdjacentPriority:       p[5] & 0x07,
		LCN:                    uint16(p[6]&0x0F)<<8 | uint16(p[7]),
	}
}

// GenSiteParams is a C_BCAST Gen_Site_Params announcement
// (Announcement_type 7), Table 7.80. Broadcast Parms 1 is reserved.
// Broadcast Parms 2 is Current Site Information (7.2.40), 8 reserved bits
// and Network Information (7.2.41). The site's identity is the System
// Identity Code every C_BCAST carries at bits 40-55.
type GenSiteParams struct {
	Reg                bool
	Backoff            uint8
	SystemIdentityCode uint16
	// Hibernating is the Hibernating_Flag of Current Site Information:
	// the TSCC is about to hibernate.
	Hibernating bool
	// RegWithoutTGSubscription is the first bit of Network Information:
	// MS register without sending their talkgroup subscription.
	RegWithoutTGSubscription bool
}

// ParseGenSiteParams decodes a Gen_Site_Params C_BCAST payload.
func ParseGenSiteParams(p [8]byte) GenSiteParams {
	return GenSiteParams{
		Reg:                      bcastReg(p),
		Backoff:                  bcastBackoff(p),
		SystemIdentityCode:       bcastSysCode(p),
		Hibernating:              p[5]&0x40 != 0,
		RegWithoutTGSubscription: p[7]&0x80 != 0,
	}
}

// SystemInfoBroadcast is the identity the vendor CSBK path (vendor.go)
// reads from a raw 8-octet payload (ParseSystemInfoBroadcast). The
// standard Gen_Site_Params announcement does not use it.
type SystemInfoBroadcast struct {
	SystemID uint16
	RFSSID   uint8
	SiteID   uint8
	NetMask  uint8
}

// ParseSystemInfoBroadcast reads a vendor (Motorola Cap+) system-info
// payload where the identity begins at octet 0. The SiteID octet doubles
// as the Capacity Plus rest-channel LCN pointer.
func ParseSystemInfoBroadcast(p [8]byte) SystemInfoBroadcast {
	return SystemInfoBroadcast{
		SystemID: binary.BigEndian.Uint16(p[0:2]),
		RFSSID:   p[2],
		SiteID:   p[3],
		NetMask:  p[4],
	}
}

// DataGrant is the parsed content of a data-channel grant CSBK —
// PD_GRANT (CSBKO 0x33, private data) or TD_GRANT (CSBKO 0x34, talkgroup
// data). The on-air content matches the voice channel-grant layout
// (LPCN + Timeslot + 24-bit target + 24-bit source); only the granted
// service (data vs voice) differs, so the parser is shared with TVGrant's
// bit layout and a Private discriminator. Unlike a voice grant a data
// grant does NOT cause the engine to retune a Voice device — packet data
// is not vocoded — so the control channel records the LCN observation for
// the band-plan learner but does not follow the call (see observeDataGrant).
type DataGrant struct {
	TargetID uint32 // 24-bit: talkgroup (TD) or subscriber (PD)
	SourceID uint32 // 24-bit subscriber
	LCN      uint16 // 12-bit logical physical channel number
	Timeslot uint8  // 0 = TS1, 1 = TS2
	Private  bool   // true = PD_GRANT (private), false = TD_GRANT (talkgroup)
}

// ParseDataGrant decodes a PD_GRANT / TD_GRANT payload. The bit layout is
// identical to ParseTVGrant; private selects PD (true) vs TD (false).
func ParseDataGrant(p [8]byte, private bool) DataGrant {
	return DataGrant{
		LCN:      uint16(p[0])<<4 | uint16(p[1])>>4,
		Timeslot: (p[1] >> 3) & 0x01,
		TargetID: uint32(p[2])<<16 | uint32(p[3])<<8 | uint32(p[4]),
		SourceID: uint32(p[5])<<16 | uint32(p[6])<<8 | uint32(p[7]),
		Private:  private,
	}
}

// Inbound (uplink) and acknowledgement CSBKs.
//
// C_RAND (CSBKO 0x1F) is the random-access service request a mobile sends
// to the TSCC on the uplink — the inbound counterpart of the outbound
// C_AHOY poll (CSBKO 0x1C). C_ACKVIT / C_ACKD / C_ACKU (0x1E / 0x20 / 0x21)
// and the negative-ack (0x26) are the acknowledged-response family. None of
// these key up voice and GopherTrunk does not act on them; they are parsed
// for control-plane visibility (debug logging) the way a reference decoder
// surfaces them.
//
// These are full CSBKs carried in their own bursts. They are NOT the DMR
// Reverse Channel (RC) — the in-call signalling that rides a burst's
// embedded-signalling field or a short MS-sourced RC burst. RC is a separate
// mechanism with its own FEC and is decoded in dmr/rc.go.
//
// Addressing follows the grant-family convention validated against the
// dsd-neo decoder: a 24-bit target at octets 2-4 and a 24-bit source at
// octets 5-7, with a leading Service octet (payload[0]) carrying the
// opcode-specific service kind. Pinned against the only real off-air
// vectors available — the C_AHOY and C_ACKD bursts in
// csbk_realvectors_test.go (C_AHOY: target 0x0002D0, source 0xFFFECA;
// C_ACKD: target 0x000345, source 0xFFFEC6). The finer per-opcode service
// sub-fields are left unparsed pending dedicated reverse-channel captures;
// no field here is invented beyond what those two vectors confirm.

// csbkTarget / csbkSource read the grant-family 24-bit target (octets 2-4)
// and source (octets 5-7) addresses shared by the addressed CSBKs.
func csbkTarget(p [8]byte) uint32 { return uint32(p[2])<<16 | uint32(p[3])<<8 | uint32(p[4]) }
func csbkSource(p [8]byte) uint32 { return uint32(p[5])<<16 | uint32(p[6])<<8 | uint32(p[7]) }

// RandomAccess is a parsed C_RAND (CSBKO 0x1F) inbound service request.
type RandomAccess struct {
	Service  uint8  // payload[0]: opcode-specific service kind
	TargetID uint32 // 24-bit
	SourceID uint32 // 24-bit requesting subscriber
}

// ParseRandomAccess decodes a C_RAND payload.
func ParseRandomAccess(p [8]byte) RandomAccess {
	return RandomAccess{Service: p[0], TargetID: csbkTarget(p), SourceID: csbkSource(p)}
}

// Ahoy is a parsed C_AHOY (CSBKO 0x1C) outbound poll / service request.
type Ahoy struct {
	Service  uint8
	TargetID uint32
	SourceID uint32
}

// ParseAhoy decodes a C_AHOY payload.
func ParseAhoy(p [8]byte) Ahoy {
	return Ahoy{Service: p[0], TargetID: csbkTarget(p), SourceID: csbkSource(p)}
}

// Ack is a parsed acknowledged-response CSBK (C_ACKVIT / C_ACKD / C_ACKU)
// or a negative acknowledgement (CSBKO 0x26). Opcode retains which variant
// it was so a single handler can log it.
type Ack struct {
	Opcode   CSBKOpcode
	Service  uint8
	TargetID uint32
	SourceID uint32
}

// ParseAck decodes an acknowledged-response / NACK payload, tagging it with
// the originating opcode.
func ParseAck(op CSBKOpcode, p [8]byte) Ack {
	return Ack{Opcode: op, Service: p[0], TargetID: csbkTarget(p), SourceID: csbkSource(p)}
}
