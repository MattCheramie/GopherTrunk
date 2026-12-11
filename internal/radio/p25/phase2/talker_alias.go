package phase2

import (
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/motorola"
)

// P25 Phase 2 talker-alias reassembly.
//
// A talker alias — the human-readable display name of a radio — is too
// long for one MAC PDU, so a system sends it as a numbered sequence of
// fragment PDUs. TalkerAliasAssembler buffers the fragments per source
// unit and emits the completed name once every block has arrived.
//
// Two models live in this file. The REAL one is the Motorola Phase 2 alias
// (#376): HEADER opcode 0x91 + DATA opcodes 0x95 (MFID 0x90) on FACCH-S,
// enciphered with the Motorola alias cipher and closed by a CRC-16, the
// source RID inline in the header (AsMotorolaAliasHeader /
// AsMotorolaAliasData + MotorolaAliasAssembler below). It is pinned against
// SDRTrunk's fragment stream and a real capture, and it is what production
// decodes: internal/sigfollow's MACDispatcher, which both the voice chain and
// the signalling follower run.
//
// The OLDER working model (OpVendorTalkerAlias 0x82: SourceID(3) +
// BlockIndex(1) + BlockCount(1) + ASCII data, TalkerAliasAssembler,
// AsTalkerAliasFragment) matches no reference and nothing in production calls
// it; it survives only for its own tests, like the rest of the pre-#1290
// working-model MAC code, and goes with that code's separate removal.

// TalkerAliasFragment is one numbered piece of a radio's talker alias.
type TalkerAliasFragment struct {
	SourceID   uint32
	BlockIndex uint8
	BlockCount uint8
	Data       []byte
}

// AsTalkerAliasFragment returns the fragment if the PDU opcode is
// OpVendorTalkerAlias, otherwise (zero, false). It is MFID-agnostic —
// both Motorola and Harris alias PDUs decode through it.
func (p MACPDU) AsTalkerAliasFragment() (TalkerAliasFragment, bool) {
	if p.Opcode != OpVendorTalkerAlias {
		return TalkerAliasFragment{}, false
	}
	if len(p.Payload) < 5 {
		return TalkerAliasFragment{}, false
	}
	f := TalkerAliasFragment{
		SourceID:   uint32(p.Payload[0])<<16 | uint32(p.Payload[1])<<8 | uint32(p.Payload[2]),
		BlockIndex: p.Payload[3],
		BlockCount: p.Payload[4],
	}
	f.Data = append([]byte(nil), p.Payload[5:]...)
	return f, true
}

// Talker-alias assembler bounds.
const (
	// aliasStaleAfter is how long an incomplete alias is kept before a
	// later Add evicts it — a lost final fragment must not leak memory.
	aliasStaleAfter = 10 * time.Second
	// aliasMaxPending caps the number of distinct source units buffered
	// at once; the oldest is dropped when the cap is reached.
	aliasMaxPending = 64
	// aliasMaxBlocks caps the block count an alias may claim.
	aliasMaxBlocks = 16
)

type aliasBuf struct {
	count   uint8
	blocks  map[uint8][]byte
	updated time.Time
}

// TalkerAliasAssembler reassembles talker-alias fragments per source
// unit. It is safe for concurrent use; construct one per ControlChannel.
type TalkerAliasAssembler struct {
	now     func() time.Time
	mu      sync.Mutex
	pending map[uint32]*aliasBuf
}

// NewTalkerAliasAssembler returns a ready assembler. now is injectable
// for tests; nil defaults to time.Now.
func NewTalkerAliasAssembler(now func() time.Time) *TalkerAliasAssembler {
	if now == nil {
		now = time.Now
	}
	return &TalkerAliasAssembler{now: now, pending: make(map[uint32]*aliasBuf)}
}

// Add feeds one fragment to the assembler. When the fragment completes
// an alias it returns (alias, sourceID, true) and forgets the source;
// otherwise (\"\", 0, false). Out-of-range or malformed fragments are
// ignored. Add is tolerant of fragments arriving in any order.
func (a *TalkerAliasAssembler) Add(f TalkerAliasFragment) (string, uint32, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.evictStaleLocked()
	if f.BlockCount == 0 || f.BlockCount > aliasMaxBlocks || f.BlockIndex >= f.BlockCount {
		return "", 0, false
	}
	buf := a.pending[f.SourceID]
	if buf == nil {
		if len(a.pending) >= aliasMaxPending {
			a.evictOldestLocked()
		}
		buf = &aliasBuf{blocks: make(map[uint8][]byte)}
		a.pending[f.SourceID] = buf
	}
	buf.count = f.BlockCount
	buf.blocks[f.BlockIndex] = append([]byte(nil), f.Data...)
	buf.updated = a.now()

	if len(buf.blocks) < int(buf.count) {
		return "", 0, false
	}
	var raw []byte
	for i := uint8(0); i < buf.count; i++ {
		b, ok := buf.blocks[i]
		if !ok {
			return "", 0, false // a duplicate filled the count but a gap remains
		}
		raw = append(raw, b...)
	}
	delete(a.pending, f.SourceID)
	return cleanAlias(raw), f.SourceID, true
}

// evictStaleLocked drops incomplete aliases older than aliasStaleAfter.
func (a *TalkerAliasAssembler) evictStaleLocked() {
	cutoff := a.now().Add(-aliasStaleAfter)
	for src, buf := range a.pending {
		if buf.updated.Before(cutoff) {
			delete(a.pending, src)
		}
	}
}

// evictOldestLocked drops the single least-recently-updated alias.
func (a *TalkerAliasAssembler) evictOldestLocked() {
	var oldestSrc uint32
	var oldest time.Time
	first := true
	for src, buf := range a.pending {
		if first || buf.updated.Before(oldest) {
			oldestSrc, oldest, first = src, buf.updated, false
		}
	}
	if !first {
		delete(a.pending, oldestSrc)
	}
}

// cleanAlias trims trailing NULs and renders the alias bytes as a
// printable ASCII string, dropping control characters.
func cleanAlias(raw []byte) string {
	out := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b >= 0x20 && b < 0x7F {
			out = append(out, b)
		}
	}
	return string(out)
}

// --- Real Motorola Phase 2 talker alias (FACCH-S, #376) ------------
//
// The on-air form (SDRTrunk ground truth, Victorian MMR) is a HEADER
// MAC PDU (opcode 0x91, MFID 0x90) followed by N DATA MAC PDUs (opcode
// 0x95). Both reassemble — header fragment first, then data blocks in
// order — into one Motorola message with the same framing as Phase 1:
// WACN|System|RadioID|cipher-alias|CRC-16. The source RID therefore
// falls out of the reassembled prefix (the motorola package decodes it).
//
// The per-PDU offsets and the nibble alignment below are anchored to the
// SDRTrunk-decoded FRAGMENT fields posted in #376 (the same bytes SDRTrunk
// concatenates into the message it decodes), so reassembly is no longer a
// guess — assembleMotorolaAliasMessage reproduces SDRTrunk's stream exactly
// (see TestMotorolaAliasReassemblesSDRTrunkFragmentStream). The cipher LUT is
// now recovered and verified too (#376/#773): this same #376 stream decodes
// end-to-end to RID 200062's real alias "CRIO 0062" with a matching CRC
// 0x6A96, pinned by TestMotorolaAliasAssemblerDecodesRealAlias. A garbled
// frame still fails safe — DecodeMessage finds no coherent SUID/length, or
// DecodeAlias flags the result unreliable, and no alias is published.
//
// Header payload layout (after ParseMACPDU strips opcode+MFID), from
// SDRTrunk MSG 9190114EF002010006BEE00164030D7E24… / FRAGMENT BEE00164030D7E24:
//
//	[0]    length
//	[1:3]  talkgroup
//	[3]    blocks to follow
//	[4]    format (1 = Unicode)
//	[5]    always 0x00
//	[6]    sequence (high nibble); the low nibble is not decoded
//	[7:]   first cipher fragment (SUID-bearing, byte-aligned), trailing FACCH CRC ignored
//
// In SDRTrunk's MotorolaTalkerAliasHeader bit indexes (counted from the
// opcode): TALKGROUP 24, BLOCK_COUNT 40, FORMAT 48, a 0x00 octet at 56,
// SEQUENCE 64 (4 bits), the SUID from 72. The header's sequence must equal
// each data block's or the blocks are dropped; it used to be read from the
// 0x00 octet, so only aliases sent with sequence 0 ever completed (the #376
// capture is sequence 0, and live sites rotate it).
//
// Data payload layout, from SDRTrunk MSG 95901101044F6FF2…63C /
// FRAGMENT 44F6FF2FA9AC3EC34432FA63C:
//
//	[0]    length
//	[1]    block number (1-based)
//	[2]    sequence (high nibble) + first cipher nibble (low nibble)
//	[3:]   cipher fragment continues, trailing FACCH CRC ignored
//
// The data fragment is therefore NIBBLE-aligned: its low nibble of [2]
// leads, and fragments concatenate as a nibble stream, not whole bytes.
//
// Fragment LENGTHS are fixed, not "to the end of the payload": the header
// carries a 64-bit fragment and each data block a 100-bit one (the lead
// nibble + 12 bytes) — the structural constants SDRTrunk's assembler uses
// (HEADER_FRAGMENT_LENGTH 64 / DATA_BLOCK_FRAGMENT_LENGTH 100, posted as
// protocol facts on #773). This matters on the LIVE path: a Phase 2 MAC
// PDU after FEC removal is 144 bits = 18 bytes, so a vendor PDU's payload
// is 16 bytes, one more than the 15-byte SDRTrunk MSG dumps the fixtures
// are built from. Slicing to the payload end therefore appended one
// trailing byte to the header fragment AND to every data fragment, each
// landing mid-stream and shifting the whole cipher region — the SUID still
// parsed (it leads the header fragment), but the name decoded to garbage
// and was dropped, exactly the "RID resolves, Talker Alias: —" symptom the
// #773 reporter saw after the nibble fix. Pinned by
// TestMotorolaAliasAssemblerDecodesFromLiveLengthPDUs and the sigfollow
// end-to-end test on 144-bit sub-frames.
const (
	aliasHeaderFragOffset = 7
	aliasHeaderFragBytes  = 8 // 64-bit header fragment
	aliasDataFragOffset   = 3
	aliasDataFragBytes    = 12 // 100-bit data fragment = lead nibble + 12 bytes
)

// MotorolaAliasHeader is a decoded FACCH-S talker-alias header PDU.
type MotorolaAliasHeader struct {
	TalkgroupID uint16
	Sequence    uint8
	BlockCount  uint8
	Fragment    []byte // first cipher fragment (carries the SUID prefix)
}

// AsMotorolaAliasHeader returns the header if the PDU is a Motorola
// FACCH-S alias header (opcode 0x91, MFID 0x90), otherwise (zero, false).
func (p MACPDU) AsMotorolaAliasHeader() (MotorolaAliasHeader, bool) {
	if p.Opcode != OpMotorolaAliasHeader || p.MFID != MFIDMotorola {
		return MotorolaAliasHeader{}, false
	}
	if len(p.Payload) < aliasHeaderFragOffset+aliasHeaderFragBytes {
		return MotorolaAliasHeader{}, false
	}
	frag := p.Payload[aliasHeaderFragOffset : aliasHeaderFragOffset+aliasHeaderFragBytes]
	return MotorolaAliasHeader{
		TalkgroupID: uint16(p.Payload[1])<<8 | uint16(p.Payload[2]),
		BlockCount:  p.Payload[3],
		Sequence:    p.Payload[6] >> 4,
		Fragment:    append([]byte(nil), frag...),
	}, true
}

// MotorolaAliasData is a decoded FACCH-S talker-alias data PDU. The
// cipher fragment is nibble-aligned: LeadNibble is the low nibble of
// payload[2] (the first cipher nibble) and Fragment is the byte-aligned
// remainder. Reassembly must concatenate LeadNibble + Fragment as a
// nibble stream, not whole bytes (see assembleMotorolaAliasMessage).
type MotorolaAliasData struct {
	BlockNumber uint8
	Sequence    uint8
	LeadNibble  uint8 // low nibble of payload[2]; first cipher nibble of the block
	Fragment    []byte
}

// AsMotorolaAliasData returns the data block if the PDU is a Motorola
// FACCH-S alias data block (opcode 0x95, MFID 0x90), otherwise
// (zero, false).
func (p MACPDU) AsMotorolaAliasData() (MotorolaAliasData, bool) {
	if p.Opcode != OpMotorolaAliasData || p.MFID != MFIDMotorola {
		return MotorolaAliasData{}, false
	}
	if len(p.Payload) < aliasDataFragOffset+aliasDataFragBytes {
		return MotorolaAliasData{}, false
	}
	frag := p.Payload[aliasDataFragOffset : aliasDataFragOffset+aliasDataFragBytes]
	return MotorolaAliasData{
		BlockNumber: p.Payload[1],
		Sequence:    p.Payload[2] >> 4,
		LeadNibble:  p.Payload[2] & 0x0F,
		Fragment:    append([]byte(nil), frag...),
	}, true
}

// MotorolaAliasResult is the outcome of feeding a fragment to a
// MotorolaAliasAssembler. Complete is true once the header and every
// data block of the same sequence have arrived and the message
// reassembled; the other fields are meaningful only then.
type MotorolaAliasResult struct {
	// Alias is the decoded talker-alias string (best-effort printable
	// ASCII). With the cipher now verified it carries the real name for a
	// clean decode (e.g. "CRIO 0062"); a garbled frame leaves it empty or
	// unreliable — see Reliable.
	Alias string
	// SourceID is the radio (subscriber) ID the alias belongs to,
	// recovered from the byte-aligned message prefix.
	SourceID uint32
	// TalkgroupID is the talkgroup carried in the alias header PDU.
	TalkgroupID uint16
	// Encoded is the reassembled cipher region (the 2n encoded-alias
	// bytes, with the CRC and any FACCH zero-pad stripped). Surfaced for
	// logging / known-RID ground truth (#773).
	Encoded []byte
	// CRCOK reports whether the reassembled message's trailing CRC-16/GSM
	// matched — confirmed against the #376 real capture (#376).
	CRCOK bool
	// Reliable is true when the decode is clean printable ASCII AND the
	// cipher is verified; the cipher is verified, so this tracks the
	// clean-ASCII flag (#773).
	Reliable bool
	// Complete is true once a full alias message reassembled.
	Complete bool
}

// MotorolaAliasAssembler reassembles the real Motorola FACCH-S talker
// alias for one active call. Construct one per voice chain; it is
// single-goroutine like phase1.MotorolaTalkerAliasBuf. AddHeader /
// AddData return a MotorolaAliasResult whose Complete is true once the
// header and every data block of the same sequence have arrived. Reliable
// is false when the decoded alias holds non-ASCII-printable characters
// (bit-error corruption surviving the CRC, #711) or the cipher is still
// gated (#773).
type MotorolaAliasAssembler struct {
	now func() time.Time

	haveHeader bool
	sequence   uint8
	blockCount uint8
	talkgroup  uint16
	header     []byte
	blocks     map[uint8][]byte
	leads      map[uint8]uint8 // per-block leading cipher nibble
	updated    time.Time
}

// NewMotorolaAliasAssembler returns a ready assembler. now is injectable
// for tests; nil defaults to time.Now.
func NewMotorolaAliasAssembler(now func() time.Time) *MotorolaAliasAssembler {
	if now == nil {
		now = time.Now
	}
	return &MotorolaAliasAssembler{
		now:    now,
		blocks: make(map[uint8][]byte),
		leads:  make(map[uint8]uint8),
	}
}

// AddHeader feeds a decoded alias header. A header with a new sequence
// resets any in-flight data blocks.
func (a *MotorolaAliasAssembler) AddHeader(h MotorolaAliasHeader) MotorolaAliasResult {
	a.evictStale()
	if h.BlockCount == 0 || h.BlockCount > aliasMaxBlocks {
		return MotorolaAliasResult{}
	}
	if !a.haveHeader || h.Sequence != a.sequence {
		a.blocks = make(map[uint8][]byte)
		a.leads = make(map[uint8]uint8)
	}
	a.haveHeader = true
	a.sequence = h.Sequence
	a.blockCount = h.BlockCount
	a.talkgroup = h.TalkgroupID
	a.header = append([]byte(nil), h.Fragment...)
	a.updated = a.now()
	return a.tryComplete()
}

// AddData feeds a decoded alias data block. Blocks whose sequence
// doesn't match the current header are ignored.
func (a *MotorolaAliasAssembler) AddData(d MotorolaAliasData) MotorolaAliasResult {
	a.evictStale()
	if !a.haveHeader || d.Sequence != a.sequence || d.BlockNumber == 0 ||
		d.BlockNumber > a.blockCount {
		return MotorolaAliasResult{}
	}
	a.blocks[d.BlockNumber] = append([]byte(nil), d.Fragment...)
	a.leads[d.BlockNumber] = d.LeadNibble
	a.updated = a.now()
	return a.tryComplete()
}

// tryComplete reassembles and decodes once the header and every data
// block are present.
func (a *MotorolaAliasAssembler) tryComplete() MotorolaAliasResult {
	if !a.haveHeader || len(a.blocks) < int(a.blockCount) {
		return MotorolaAliasResult{}
	}
	blocks := make([][]byte, 0, a.blockCount)
	leads := make([]uint8, 0, a.blockCount)
	for i := uint8(1); i <= a.blockCount; i++ {
		b, ok := a.blocks[i]
		if !ok {
			return MotorolaAliasResult{}
		}
		blocks = append(blocks, b)
		leads = append(leads, a.leads[i])
	}
	talkgroup := a.talkgroup
	decoded, ok := motorola.DecodeMessage(assembleMotorolaAliasMessage(a.header, blocks, leads))
	if !ok {
		return MotorolaAliasResult{}
	}
	a.reset()
	// A clean decode yields the real alias string; an empty or unreliable
	// one (garbled fragments) still completes so the source RID and the
	// reassembled ciphertext are reported. The publish path drops an empty
	// alias but always surfaces the RID and ciphertext (#773).
	return MotorolaAliasResult{
		Alias:       decoded.Alias,
		SourceID:    decoded.RadioID,
		TalkgroupID: talkgroup,
		Encoded:     decoded.Encoded,
		CRCOK:       decoded.CRCOK,
		Reliable:    decoded.AliasReliable,
		Complete:    true,
	}
}

// assembleMotorolaAliasMessage rebuilds the packed Motorola alias message
// from the byte-aligned header fragment and the nibble-aligned data
// fragments. Each data block contributes a leading cipher nibble (the low
// nibble of its sequence octet) followed by its byte-aligned fragment, so
// the fragments must be concatenated as a nibble stream and only then
// packed back to bytes — matching SDRTrunk's reassembled FRAGMENT stream
// (#376/#773). A whole-byte concatenation drops each block's leading
// nibble and shifts the entire cipher region by 4 bits, which is what made
// the decode fail safe to an empty alias.
func assembleMotorolaAliasMessage(header []byte, blocks [][]byte, leads []uint8) []byte {
	nibs := bytesToNibbles(header)
	for i, b := range blocks {
		nibs = append(nibs, leads[i]&0x0F)
		nibs = append(nibs, bytesToNibbles(b)...)
	}
	return packNibbles(nibs)
}

// bytesToNibbles expands each byte into its high then low nibble.
func bytesToNibbles(b []byte) []uint8 {
	nibs := make([]uint8, 0, len(b)*2)
	for _, v := range b {
		nibs = append(nibs, v>>4, v&0x0F)
	}
	return nibs
}

// packNibbles packs a nibble stream MSB-first into bytes. A trailing odd
// nibble (the message should be byte-aligned once every block is present)
// is left-justified into a final byte so no cipher data is silently lost.
func packNibbles(nibs []uint8) []byte {
	out := make([]byte, 0, (len(nibs)+1)/2)
	for i := 0; i < len(nibs); i += 2 {
		hi := nibs[i] & 0x0F
		var lo uint8
		if i+1 < len(nibs) {
			lo = nibs[i+1] & 0x0F
		}
		out = append(out, hi<<4|lo)
	}
	return out
}

func (a *MotorolaAliasAssembler) evictStale() {
	if !a.haveHeader {
		return
	}
	if a.now().Sub(a.updated) > aliasStaleAfter {
		a.reset()
	}
}

func (a *MotorolaAliasAssembler) reset() {
	a.haveHeader = false
	a.sequence = 0
	a.blockCount = 0
	a.talkgroup = 0
	a.header = nil
	a.blocks = make(map[uint8][]byte)
	a.leads = make(map[uint8]uint8)
	a.updated = time.Time{}
}
