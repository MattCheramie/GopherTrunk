package tetra

// TETRA lower-MAC PDU parsing (ETSI EN 300 392-2 §21). The physical layer
// recovers type-1 bits for a logical channel (SCH/F, SCH/HD); those bits are a
// MAC PDU, not a Layer-3 PDU. The MAC PDU frames the TM-SDU (the LLC/L3 PDU) and
// — for MAC-RESOURCE — carries the channel-allocation element that assigns a
// call's traffic carrier + timeslot. A CMCE voice grant is therefore reached
// only by parsing the MAC header, extracting the TM-SDU, and (for the physical
// resource) reading the MAC channel-allocation element.
//
// Field widths follow EN 300 392-2 §21.4.3.1 (MAC-RESOURCE) and §21.5.2
// (channel allocation), cross-checked against osmo-tetra's decoder. Bits are
// carried one-per-byte, MSB first — the shape DecodeSCHF / DecodeSCHHD return.

// MACPDUType is the 2-bit MAC PDU type that opens every downlink MAC PDU
// (§21.4.1).
type MACPDUType uint8

const (
	MACPDUResource  MACPDUType = 0 // MAC-RESOURCE — carries a TM-SDU + optional grant
	MACPDUFragEnd   MACPDUType = 1 // MAC-FRAG (subtype 0) / MAC-END (subtype 1)
	MACPDUBroadcast MACPDUType = 2 // SYSINFO / ACCESS-DEFINE
	MACPDUSuppl     MACPDUType = 3 // MAC-U-SIGNAL / supplementary
)

// MAC-FRAG/END subtype (the bit following the 2-bit MAC PDU type when
// MACPDUType == MACFragEnd).
const (
	macFrag uint8 = 0
	macEnd  uint8 = 1
)

// Broadcast sub-types (the 2 bits following the MAC PDU type when
// MACPDUType == MACPDUBroadcast), EN 300 392-2 §21.4.4.
const (
	TETRAMACBcastSysInfo      uint8 = 0 // SYSINFO
	TETRAMACBcastAccessDefine uint8 = 1 // ACCESS-DEFINE
)

// Address types (§21.4.3.1). addrLenBits gives the address element width for
// each; NULL carries no address (and the PDU no TM-SDU).
const (
	addrNull     uint8 = 0
	addrSSI      uint8 = 1
	addrEventLbl uint8 = 2
	addrUSSI     uint8 = 3
	addrSMI      uint8 = 4
	addrSSIEvent uint8 = 5
	addrSSIUsage uint8 = 6
	addrSMIEvent uint8 = 7
)

var addrLenBits = [8]int{
	addrNull:     0,
	addrSSI:      24,
	addrEventLbl: 10,
	addrUSSI:     24,
	addrSMI:      24,
	addrSSIEvent: 34, // 24 + 10
	addrSSIUsage: 30, // 24 + 6
	addrSMIEvent: 34, // 24 + 10
}

// macLenStartFragment / macLenSecondStolen are the reserved length-indication
// values (§21.4.3.1): a start fragment continues the TM-SDU in a following
// MAC-FRAG/MAC-END; the second-stolen marker flags a stolen half-slot.
const (
	macLenStartFragment uint8 = 0x3f
	macLenSecondStolen  uint8 = 0x3e
)

// bitReader walks a one-bit-per-byte slice MSB-first.
type bitReader struct {
	bits []byte
	pos  int
}

func (r *bitReader) remaining() int { return len(r.bits) - r.pos }

// u reads n bits as an unsigned integer, MSB first. A read past the end
// returns whatever bits are available shifted into place and marks the reader
// exhausted by advancing pos past the end.
func (r *bitReader) u(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		v <<= 1
		if r.pos < len(r.bits) {
			v |= uint32(r.bits[r.pos] & 1)
		}
		r.pos++
	}
	return v
}

func (r *bitReader) bit() uint8 { return uint8(r.u(1)) }

// MACAddress is the addressed party of a MAC-RESOURCE PDU (§21.4.3.1).
type MACAddress struct {
	Type        uint8
	SSI         uint32 // 24-bit short subscriber identity (individual or group)
	EventLabel  uint16 // 10-bit
	UsageMarker uint8  // 6-bit (addrSSIUsage)
}

// ChannelAllocation is the MAC channel-allocation element (§21.5.2): the
// physical traffic resource assigned to a call. CarrierNumber resolves to Hz
// via the band plan; Timeslot is the "timeslot assigned" element as sent, a
// bit map and not a number (see firstAssignedTimeslot).
type ChannelAllocation struct {
	AllocationType uint8
	Timeslot       uint8 // 4-bit "timeslot assigned" bit map: 8 = timeslot 1 ... 1 = timeslot 4
	ULDL           uint8 // 2-bit up/downlink assignment
	CLCHPermission bool
	CellChange     bool
	CarrierNumber  uint16 // 12-bit main carrier number
	ExtCarrier     bool
	FreqBand       uint8 // 4-bit (ext carrier)
	FreqOffset     uint8 // 2-bit (ext carrier)
	DuplexSpacing  uint8 // 3-bit (ext carrier)
	ReverseOper    bool  // (ext carrier)
	MonitPattern   uint8 // 2-bit
}

// MACResource is a decoded downlink MAC-RESOURCE PDU. TMSDUBitOffset is the bit
// index (into the type-1 bit slice passed to ParseMACResource) at which the
// TM-SDU (Layer-3 PDU) begins.
type MACResource struct {
	FillBits       bool
	GrantPosition  bool
	EncryptionMode uint8
	Encrypted      bool
	RandomAccess   bool
	LengthInd      uint8
	NullPDU        bool // address type NULL — no TM-SDU
	StartFragment  bool // TM-SDU continues in a following MAC-FRAG/MAC-END
	Address        MACAddress
	SlotGranting   bool
	ChanAlloc      *ChannelAllocation // nil when no allocation present
	TMSDUBitOffset int
}

// firstAssignedTimeslot reads a channel allocation's 4-bit "timeslot
// assigned" element (EN 300 392-2 §21.5.2, Table 21.87) and returns the
// lowest-numbered timeslot it assigns, 1..4, or 0 when it assigns none.
//
// The element is a bit map, first bit sent = timeslot 1: 1000 is "allocation
// of timeslot 1" (§23.5.4.2.1), 0001 "Timeslot number 4" and 1111 "All four
// timeslots" (Table 21.87). 0000 assigns no channel: it sends the MS to its
// common control channel (§23.5.4.3.2). A voice channel is one timeslot; a
// channel of several (multi-slot data, a two-slot SCCH) is named here by its
// first.
func firstAssignedTimeslot(assigned uint8) uint8 {
	for tn := uint8(1); tn <= 4; tn++ {
		if assigned&timeslotBit(tn) != 0 {
			return tn
		}
	}
	return 0
}

// parseChanAlloc reads the channel-allocation element at the reader's cursor
// (§21.5.2). Mirrors osmo-tetra's macpdu_decode_chan_alloc, including the
// extended-carrier and augmented (ul_dl==0) branches so the cursor lands
// correctly past the element.
func parseChanAlloc(r *bitReader) ChannelAllocation {
	ca := ChannelAllocation{
		AllocationType: uint8(r.u(2)),
		Timeslot:       uint8(r.u(4)),
		ULDL:           uint8(r.u(2)),
		CLCHPermission: r.bit() == 1,
		CellChange:     r.bit() == 1,
		CarrierNumber:  uint16(r.u(12)),
	}
	if r.bit() == 1 {
		ca.ExtCarrier = true
		ca.FreqBand = uint8(r.u(4))
		ca.FreqOffset = uint8(r.u(2))
		ca.DuplexSpacing = uint8(r.u(3))
		ca.ReverseOper = r.bit() == 1
	}
	ca.MonitPattern = uint8(r.u(2))
	if ca.MonitPattern == 0 {
		r.u(2) // monitoring pattern for frame 18
	}
	if ca.ULDL == 0 {
		// Augmented channel-allocation element (§21.5.2a).
		r.u(2) // up/downlink assigned
		r.u(3) // bandwidth
		r.u(3) // modulation
		r.u(3) // max uplink QAM modulation
		r.u(3) // reserved
		r.u(3) // conforming channel status
		r.u(4) // BS link imbalance
		r.u(5) // BS transmit power relative to main carrier
		nap := r.u(2)
		if nap == 1 {
			r.u(11) // napping information (§21.5.2c)
		}
		r.u(4) // reserved
		if r.bit() == 1 {
			r.u(16)
		}
		if r.bit() == 1 {
			r.u(16)
		}
		r.u(1)
	}
	return ca
}

// ParseMACResource decodes a downlink MAC-RESOURCE PDU from type-1 bits
// (one-per-byte, MSB first). Returns (zero, false) if the leading MAC PDU type
// is not MAC-RESOURCE or the header is truncated. A NULL-address PDU returns
// with NullPDU set and no TM-SDU. isDecrypted lets the caller assert a payload
// has already been deciphered so a channel-allocation element behind an
// encryption flag is still parsed.
func ParseMACResource(bits []byte, isDecrypted bool) (MACResource, bool) {
	if len(bits) < 16 {
		return MACResource{}, false
	}
	r := &bitReader{bits: bits}
	if MACPDUType(r.u(2)) != MACPDUResource {
		return MACResource{}, false
	}
	m := MACResource{
		FillBits:      r.bit() == 1,
		GrantPosition: r.bit() == 1,
	}
	m.EncryptionMode = uint8(r.u(2))
	m.Encrypted = m.EncryptionMode > 0 && !isDecrypted
	m.RandomAccess = r.bit() == 1
	m.LengthInd = uint8(r.u(6))
	m.StartFragment = m.LengthInd == macLenStartFragment
	m.Address.Type = uint8(r.u(3))
	if m.Address.Type == addrNull {
		m.NullPDU = true
		m.TMSDUBitOffset = r.pos
		return m, true
	}
	// Read the address fields, then advance the cursor by the type's full width.
	addrStart := r.pos
	switch m.Address.Type {
	case addrSSI, addrUSSI, addrSMI:
		m.Address.SSI = r.u(24)
	case addrEventLbl:
		m.Address.EventLabel = uint16(r.u(10))
	case addrSSIEvent, addrSMIEvent:
		m.Address.SSI = r.u(24)
		m.Address.EventLabel = uint16(r.u(10))
	case addrSSIUsage:
		m.Address.SSI = r.u(24)
		m.Address.UsageMarker = uint8(r.u(6))
	default:
		return MACResource{}, false
	}
	r.pos = addrStart + addrLenBits[m.Address.Type]

	if r.bit() == 1 { // power control present
		r.u(4)
	}
	if r.bit() == 1 { // slot granting present
		m.SlotGranting = true
		r.u(4) // number of slots granted
		r.u(4) // delay
	}
	if r.bit() == 1 && !m.Encrypted { // channel allocation present
		ca := parseChanAlloc(r)
		m.ChanAlloc = &ca
	}
	m.TMSDUBitOffset = r.pos
	return m, true
}

// SysInfo holds the cell's frequency parameters decoded from a MAC broadcast
// SYSINFO PDU (§21.4.4.1, Table 21.65): the main carrier number plus the fields
// that place it on an absolute frequency — frequency band, offset, duplex
// spacing and reverse operation. See freq.go for the frequency arithmetic.
type SysInfo struct {
	MainCarrier   uint16 // 12-bit main carrier number (25 kHz steps)
	FreqBand      uint8  // 4-bit frequency band (base = band × 100 MHz)
	Offset        uint8  // 2-bit offset (0 / +6.25 / -6.25 / +12.5 kHz)
	DuplexSpacing uint8  // 3-bit duplex spacing selector (for the uplink)
	ReverseOper   bool   // reverse operation: add duplex spacing instead of subtract
}

// ParseSysInfo decodes the cell's frequency parameters from a MAC broadcast
// SYSINFO PDU (type-1 bits, one-per-byte MSB first): MAC PDU type (2) = broadcast
// + broadcast type (2) = SYSINFO + main carrier (12) + frequency band (4) +
// offset (2) + duplex spacing (3) + reverse operation (1), per EN 300 392-2
// §21.4.4.1 Table 21.65. Returns (zero, false) unless the PDU is a broadcast
// whose subtype is SYSINFO.
func ParseSysInfo(bits []byte) (SysInfo, bool) {
	if len(bits) < 26 { // 2+2+12+4+2+3+1
		return SysInfo{}, false
	}
	r := &bitReader{bits: bits}
	if MACPDUType(r.u(2)) != MACPDUBroadcast {
		return SysInfo{}, false
	}
	if r.u(2) != uint32(TETRAMACBcastSysInfo) {
		return SysInfo{}, false
	}
	return SysInfo{
		MainCarrier:   uint16(r.u(12)),
		FreqBand:      uint8(r.u(4)),
		Offset:        uint8(r.u(2)),
		DuplexSpacing: uint8(r.u(3)),
		ReverseOper:   r.bit() == 1,
	}, true
}

// SysInfoMainCarrier extracts just the cell's own main carrier number from a MAC
// broadcast SYSINFO PDU. Thin wrapper over ParseSysInfo for callers that only
// need the carrier number.
func SysInfoMainCarrier(bits []byte) (uint16, bool) {
	si, ok := ParseSysInfo(bits)
	return si.MainCarrier, ok
}

// macPDULengthBits converts a 6-bit MAC length indication to the total MAC PDU
// length in BITS, measured from the PDU's first bit (§21.4.3.1). The coding is
// octets for the π/4-DQPSK channels — osmo-tetra's decode_length returns
// length_ind octets for 1..0x3a (its Y2/Z2 multipliers are 1 for QPSK) and
// rx_resrc bounds the SDU with macpdu_length*8; tetra-kit extracts the SDU as
// decodeLength(li)*8 - pos. Returns 0 for the reserved/marker values (0,
// 0x3b..0x3f: invalid, second-half stolen, start fragment), meaning "no bound
// known — the PDU runs to the block end".
func macPDULengthBits(li uint8) int {
	if li == 0 || li > 0x3a {
		return 0
	}
	return int(li) * 8
}

// stripFillBits removes trailing MAC fill bits from a PDU tail: a single '1'
// followed by zero or more '0's (§23.4.3.2 — "the first fill bit shall be set
// to 1 and any subsequent fill bits set to 0", so stripping walks the tail in
// reverse). Mirrors tetra-kit's removeFillBits. Call it only when the PDU's
// fill-bit indication is set; a tail of all zeros (malformed — no fill '1' to
// anchor on) strips to empty rather than guessing.
func stripFillBits(bits []byte) []byte {
	end := len(bits)
	for end > 0 && bits[end-1] == 0 {
		end--
	}
	if end > 0 {
		end-- // the '1' that opens the fill run
	}
	return bits[:end]
}

// tmSDU returns the TM-SDU (Layer-3 PDU) bits following the MAC header, as a
// one-bit-per-byte slice. Returns nil when the offset runs past the block or
// the PDU carries no TM-SDU (null / start-fragment-with-nothing).
//
// The SDU is bounded by the header's length indication (total PDU length in
// octets) and stripped of trailing fill bits when the fill-bit indication is
// set — both per osmo-tetra rx_resrc / tetra-kit. Without the bound, whatever
// follows the L3 PDU inside the MAC block (fill bits, or a further multiplexed
// MAC PDU, §23.4.3.1) leaked into the TL-SDU; harmless to parsers that read a
// fixed prefix, but a parser with trailing presence bits — ParseDNwrkBroadcast's
// last neighbour cell — read the leaked bits as phantom optional fields
// (e.g. a frequency-band extension of garbage ⇒ a bogus 1.5 GHz neighbour).
// Deterministic tail content repeats bit-identically across rebroadcasts, so
// the corruption also defeated confirm-twice dedup downstream.
func (m MACResource) tmSDU(bits []byte) []byte {
	if m.NullPDU || m.TMSDUBitOffset >= len(bits) {
		return nil
	}
	end := len(bits)
	if n := macPDULengthBits(m.LengthInd); n > 0 && n < end {
		end = n
	}
	if end <= m.TMSDUBitOffset {
		return nil
	}
	sdu := bits[m.TMSDUBitOffset:end]
	if m.FillBits {
		sdu = stripFillBits(sdu)
	}
	if len(sdu) == 0 {
		return nil
	}
	return sdu
}

// macFragmentSubtype reports the MAC-FRAG/MAC-END subtype for a PDU whose
// leading MAC PDU type is MACFragEnd.
func macFragmentSubtype(bits []byte) (uint8, bool) {
	if len(bits) < 3 {
		return 0, false
	}
	r := &bitReader{bits: bits}
	if MACPDUType(r.u(2)) != MACPDUFragEnd {
		return 0, false
	}
	return r.bit(), true
}

// macFragmentPayload returns the fragment payload bits of a MAC-FRAG/MAC-END
// PDU, per EN 300 392-2 §21.4.3.3/.4 as implemented by osmo-tetra's
// rx_macfrag/rx_macend (the proven on-air reference):
//
//	MAC-FRAG: type (2) + subtype (1) + fill-bit indication (1), then the fragment.
//	MAC-END:  type (2) + subtype (1) + fill-bit indication (1) + position of
//	          grant (1) + length indication (6) + slot-granting flag (1, +8
//	          when set) + channel-allocation flag (1, +variable when set),
//	          then the fragment.
//
// The MAC-END layout is Table 21.59 (§21.4.3.3, the downlink MAC-END; §21.4.3.4
// is MAC-D-BLCK). It used to omit the "position of grant" bit, so the length
// indication, both flags and the payload start were all read one bit early;
// the synthetic encoder shared the omission. osmo-tetra's rx_macend reads the
// bit too. π/4-DQPSK carries no immediate-napping flag and only the basic
// (8-bit) slot-granting element (Table 21.59 notes 2-4).
//
// The MAC-FRAG header shape is verified against a real capture: the old reader
// skipped MAC-FRAG's fill-bit indication (and MAC-END's two flags), so EVERY
// reassembled multi-block TM-SDU carried one stray bit at each fragment seam —
// invisible to the round-trip test (its encoder shared the same wrong layout,
// the #764/#771 self-consistent trap) and to single-block PDUs, but corrupting
// every fragmented L3 PDU from the seam onward. Found because a real
// D-NWRK-BROADCAST's neighbour list decoded its first ~two cells (before the
// seam) and garbage after it; deleting exactly one bit at the seam made all
// seven advertised cells decode cleanly.
// Like tmSDU, the payload honours the header's own boundary metadata — the
// MAC-END length indication bounds the PDU and a set fill-bit indication
// strips the trailing fill run — so the reassembled TM-SDU ends where the PDU
// ends instead of at the block end (see tmSDU for why leaked tail bits are not
// harmless).
func macFragmentPayload(bits []byte) []byte {
	payload, _ := parseMACFragment(bits, false)
	return payload
}

// macEndAssociatedOffset returns the bit offset, from the start of a downlink
// MAC-END at the start of a blockBits-long remainder of a MAC block, at which
// an associated PDU starts (§23.4.2.3), or 0 when none can follow. It is
// associatedPDUOffset for a MAC-END: the length indication (Table 21.59, the
// whole PDU, header included) must be a real length, cover the header that
// is in the clear, and leave room for at least a downlink Null PDU. The clear
// header ends at the channel allocation flag: on an encrypted chain the
// element after it is ciphertext (EN 300 392-7 §6.7.1.2), and a MAC-END does
// not say whether its chain is encrypted.
func macEndAssociatedOffset(bits []byte) int {
	sub, ok := macFragmentSubtype(bits)
	if !ok || sub != macEnd {
		return 0
	}
	r := &bitReader{bits: bits}
	r.u(3)  // MAC PDU type + subtype
	r.bit() // fill-bit indication
	r.bit() // position of grant
	n := macPDULengthBits(uint8(r.u(6)))
	if r.bit() == 1 {
		r.u(8) // basic slot granting element
	}
	r.bit() // channel allocation flag
	if n == 0 || n < r.pos || len(bits)-n < macNullPDUBits {
		return 0
	}
	return n
}

// parseMACFragment is macFragmentPayload that also returns a MAC-END's
// channel allocation element (nil when absent, for a MAC-FRAG, or when it
// cannot be read). encrypted is the encryption state of the MAC-RESOURCE that
// started the chain: a MAC-END has no address or encryption mode of its own,
// it continues that MAC-RESOURCE's TM-SDU.
//
// A fragmented message's channel allocation rides only in the MAC-END
// (EN 300 392-2 §23.5.4.1: it "shall be included within the MAC-END PDU and
// shall not be included within the MAC-RESOURCE PDU"). With encryption on,
// "all information following the channel allocation flag shall be encrypted"
// in the MAC-END (EN 300 392-7 §6.7.1.2), so the element's length is unknown:
// it is not parsed and the payload starts right after the flag, the same way
// ParseMACResource handles an encrypted MAC-RESOURCE. The payload is then
// ciphertext from the first bit (allocation included) either way.
func parseMACFragment(bits []byte, encrypted bool) ([]byte, *ChannelAllocation) {
	sub, ok := macFragmentSubtype(bits)
	if !ok {
		return nil, nil
	}
	r := &bitReader{bits: bits}
	r.u(3)               // MAC PDU type + subtype
	fill := r.bit() == 1 // fill-bit indication (present on MAC-FRAG and MAC-END alike)
	end := len(bits)
	var alloc *ChannelAllocation
	if sub == macEnd {
		r.bit() // position of grant (Table 21.59)
		if n := macPDULengthBits(uint8(r.u(6))); n > 0 && n < end {
			end = n
		}
		if r.bit() == 1 {
			r.u(8) // basic slot granting element (§21.5.6)
		}
		if r.bit() == 1 && !encrypted {
			ca := parseChanAlloc(r) // variable-length channel allocation (§21.5.2)
			// An element that runs past the PDU was not one: the payload
			// would start beyond the end, and the allocation is garbage.
			if r.pos <= end {
				alloc = &ca
			}
		}
	}
	if r.pos >= end {
		return nil, alloc
	}
	payload := bits[r.pos:end]
	if fill {
		payload = stripFillBits(payload)
	}
	if len(payload) == 0 {
		return nil, alloc
	}
	return payload, alloc
}
