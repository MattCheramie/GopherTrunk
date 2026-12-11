package phase2

import (
	"testing"
)

// The Motorola Phase 2 talker alias carries a 4-bit SEQUENCE in the header
// (opcode 0x91) and in every data block (opcode 0x95); the assembler joins a
// header to the blocks whose sequence matches. Field positions are SDRTrunk's
// MotorolaTalkerAliasHeader / MotorolaTalkerAliasDataBlock bit indexes,
// counted from the opcode's first bit:
//
//	header: MFID 8, length 16, TALKGROUP 24 (16), BLOCK_COUNT 40 (8),
//	        FORMAT 48 (8), an octet at 56 that is always 0x00,
//	        SEQUENCE 64 (4), first fragment 72..135 (64 bits)
//	data:   MFID 8, length 16, BLOCK_NUMBER 24 (8), SEQUENCE 32 (4),
//	        fragment 36..135 (100 bits)
//
// The messages are built with macMessage from those indexes, so nothing here
// shares code with AsMotorolaAliasHeader / AsMotorolaAliasData.

// hexFields lays a string of hex nibbles out from bit, one 4-bit field per
// nibble.
func hexFields(t *testing.T, bit int, nibbles string) []macField {
	t.Helper()
	fs := make([]macField, 0, len(nibbles))
	for i, c := range nibbles {
		var v uint32
		switch {
		case c >= '0' && c <= '9':
			v = uint32(c - '0')
		case c >= 'A' && c <= 'F':
			v = uint32(c-'A') + 10
		default:
			t.Fatalf("bad nibble %q", c)
		}
		fs = append(fs, macField{bit + 4*i, 4, v})
	}
	return fs
}

// TestMotorolaAliasSequenceFromReferenceBitIndexes builds the #376 alias
// (RID 200062, "CRIO 0062") with a NON-ZERO sequence, the case the #376
// capture (sequence 0) could not show, and a non-zero low nibble in the
// sequence octet. The header parser read the sequence from the always-zero
// octet at bit 56, so every header looked like sequence 0 and only aliases
// sent with sequence 0 ever completed.
func TestMotorolaAliasSequenceFromReferenceBitIndexes(t *testing.T) {
	const seq = 0x9
	// Fragment contents are SDRTrunk's FRAGMENT fields for #376.
	header := macMessage(t, 17, 0x91, append([]macField{
		{8, 8, 0x90},    // MFID
		{16, 8, 17},     // length
		{24, 16, 20208}, // talkgroup
		{40, 8, 2},      // block count
		{48, 8, 1},      // format
		{56, 8, 0x00},   // always 0x00
		{64, 4, seq},    // sequence
		{68, 4, 0xA},    // low nibble of the sequence octet (not the sequence)
	}, hexFields(t, 72, "BEE00164030D7E24")...)...)
	data := []MACPDU{
		macMessage(t, 17, 0x95, append([]macField{
			{8, 8, 0x90}, {16, 8, 17}, {24, 8, 1}, {32, 4, seq},
		}, hexFields(t, 36, "44F6FF2FA9AC3EC34432FA63C")...)...),
		macMessage(t, 17, 0x95, append([]macField{
			{8, 8, 0x90}, {16, 8, 17}, {24, 8, 2}, {32, 4, seq},
		}, hexFields(t, 36, "C81C3C5D96A96000000000000")...)...),
	}

	h, ok := header.AsMotorolaAliasHeader()
	if !ok {
		t.Fatal("AsMotorolaAliasHeader returned !ok")
	}
	if h.Sequence != seq {
		t.Errorf("header Sequence = %d, want %d", h.Sequence, seq)
	}
	if h.TalkgroupID != 20208 || h.BlockCount != 2 {
		t.Errorf("header talkgroup/blocks = %d/%d, want 20208/2", h.TalkgroupID, h.BlockCount)
	}

	a := NewMotorolaAliasAssembler(nil)
	a.AddHeader(h)
	var res MotorolaAliasResult
	for i, pdu := range data {
		d, ok := pdu.AsMotorolaAliasData()
		if !ok {
			t.Fatalf("AsMotorolaAliasData(%d) returned !ok", i+1)
		}
		if d.Sequence != seq || d.BlockNumber != uint8(i+1) {
			t.Errorf("data %d: sequence/block = %d/%d, want %d/%d", i+1, d.Sequence, d.BlockNumber, seq, i+1)
		}
		res = a.AddData(d)
	}
	if !res.Complete {
		t.Fatal("header + both data blocks of the same sequence did not complete the alias")
	}
	if res.SourceID != 200062 || res.Alias != "CRIO 0062" || !res.Reliable || !res.CRCOK {
		t.Errorf("got rid=%d alias=%q reliable=%v crc_ok=%v, want 200062 %q true true",
			res.SourceID, res.Alias, res.Reliable, res.CRCOK, "CRIO 0062")
	}
}
