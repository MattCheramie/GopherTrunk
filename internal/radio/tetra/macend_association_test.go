package tetra

import "testing"

// A MAC-END can be followed by other PDUs in its block (§23.4.2.3), and
// #1530 named the case: "A MAC-RESOURCE that follows a MAC-END (or another
// short PDU) in the same block is dropped". The association walk stopped at
// a MAC-END because its length indication was read one bit early; with the
// header read as Table 21.59 lays it out, the walk continues at that length.

// padMACEnd fill-pads a built MAC-END to the octet length its length
// indication states (§23.4.3.2), setting the fill-bit indication: the shape a
// BS sends for a MAC-END that is not the last PDU in its block.
func padMACEnd(pdu []byte) []byte {
	if len(pdu)%8 != 0 {
		pdu[3] = 1 // fill-bit indication
		pdu = append(pdu, 1)
		for len(pdu)%8 != 0 {
			pdu = append(pdu, 0)
		}
	}
	return pdu
}

// setMACEndLength overwrites a MAC-END's length indication (bits 5..10).
func setMACEndLength(pdu []byte, li uint8) []byte {
	for i := 0; i < 6; i++ {
		pdu[5+i] = (li >> (5 - i)) & 1
	}
	return pdu
}

// TestIngestMACWalksPastMACEnd: a block whose first PDU is the MAC-END that
// completes a fragmented D-SETUP, followed by a MAC-RESOURCE granting another
// group, publishes both grants. Fails before the walk continued after a
// MAC-END: only the chain's grant was published.
func TestIngestMACWalksPastMACEnd(t *testing.T) {
	cc, sub := newAssociationCC(t)
	tmsdu := cmceSetupTMSDU(0x1234)
	split := len(tmsdu) - 16
	ingestMACAt(cc, 0, macResourceStartNoAlloc(assocGroupA, 0, tmsdu[:split]))
	end := padMACEnd(macEndWithAlloc(2716, assignTS4, tmsdu[split:]))
	next := padMACResource(macResourceGrant(assocGroupB, 2717, assignTS3, cmceSetupTMSDU(0x1235)))
	ingestMACAt(cc, 1020, associatedBlock(t, end, next))

	groups := grantGroups(sub)
	if !groups[assocGroupA] {
		t.Error("no grant from the MAC-END's channel allocation for the chain's group")
	}
	if !groups[assocGroupB] {
		t.Error("no grant for the MAC-RESOURCE after the MAC-END (association walk stopped at the MAC-END)")
	}
}

// TestIngestMACWalksPastStrayMACEnd: the walk does not depend on the MAC-END
// completing a chain. Its length indication is in its own block, covered by
// that block's CRC; a MAC-END whose start fragment was lost still bounds
// itself.
func TestIngestMACWalksPastStrayMACEnd(t *testing.T) {
	cc, sub := newAssociationCC(t)
	end := padMACEnd(macEndWithAlloc(2716, assignTS4, cmceSetupTMSDU(0x1234)[:16]))
	next := padMACResource(macResourceGrant(assocGroupB, 2717, assignTS3, cmceSetupTMSDU(0x1235)))
	ingestMACAt(cc, 0, associatedBlock(t, end, next))

	groups := grantGroups(sub)
	if !groups[assocGroupB] {
		t.Error("no grant for the MAC-RESOURCE after a MAC-END with no chain in progress")
	}
	if len(groups) != 1 {
		t.Errorf("granted groups %v, want only group B (a stray MAC-END's allocation has no addressee)", groups)
	}
}

// TestIngestMACEndWalkStopRules: the walk continues after a MAC-END only at a
// real length indication that covers the MAC-END's clear header and leaves
// room for a Null PDU. In each case a grant for group B sits where a naive
// walk would find it.
func TestIngestMACEndWalkStopRules(t *testing.T) {
	end := func() []byte { return padMACEnd(macEndWithAlloc(2716, assignTS4, cmceSetupTMSDU(0x1234)[:16])) }
	next := func() []byte {
		return padMACResource(macResourceGrant(assocGroupB, 2717, assignTS3, cmceSetupTMSDU(0x1235)))
	}
	cases := []struct {
		name  string
		block func(t *testing.T) []byte
	}{
		{"reserved length 0", func(t *testing.T) []byte {
			return associatedBlock(t, setMACEndLength(end(), 0), next())
		}},
		{"reserved length 0x3b", func(t *testing.T) []byte {
			return associatedBlock(t, setMACEndLength(end(), 0x3b), next())
		}},
		{"length shorter than the clear header", func(t *testing.T) []byte {
			// One octet: the 13-bit header alone runs past it.
			return associatedBlock(t, setMACEndLength(end(), 1), next())
		}},
		{"length runs past the block", func(t *testing.T) []byte {
			b := append(setMACEndLength(end(), 0x3a), next()...) // 464 bits
			return fillMACBlock(b, schFBlockBits)
		}},
		{"fill bits after the MAC-END", func(t *testing.T) []byte {
			b := fillMACBlock(end(), schFBlockBits-len(next()))
			return append(b, next()...)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cc, sub := newAssociationCC(t)
			ingestMACAt(cc, 0, tc.block(t))
			if grantGroups(sub)[assocGroupB] {
				t.Error("published a grant from bits past a boundary the walk must not cross")
			}
		})
	}
}

// TestMACEndAssociatedOffset pins the offset rule on hand-built headers:
// position of grant at bit 4, length indication at bits 5..10 (Table 21.59).
func TestMACEndAssociatedOffset(t *testing.T) {
	header := func(pog, sg, ca uint8, li uint8) []byte {
		w := &cmceBitWriter{}
		w.u(uint64(MACPDUFragEnd), 2)
		w.u(uint64(macEnd), 1)
		w.u(0, 1)           // fill-bit indication
		w.u(uint64(pog), 1) // position of grant
		w.u(uint64(li), 6)  // length indication
		w.u(uint64(sg), 1)  // slot granting flag
		if sg == 1 {
			w.u(0xA5, 8)
		}
		w.u(uint64(ca), 1) // channel allocation flag
		return fillMACBlock(w.bits, schFBlockBits)
	}
	cases := []struct {
		name        string
		pog, sg, ca uint8
		li          uint8
		want        int
	}{
		{"four octets", 0, 0, 0, 4, 32},
		{"position of grant set does not shift the length", 1, 0, 0, 4, 32},
		{"slot granting element inside the length", 0, 1, 0, 3, 24},
		{"slot granting element past a 2-octet length", 0, 1, 0, 2, 0},
		{"channel allocation flag set", 0, 0, 1, 4, 32},
		{"16 bits left is a Null PDU", 0, 0, 0, 31, 248},
		{"12 bits left is fill", 0, 0, 0, 32, 0},
		{"reserved 0", 0, 0, 0, 0, 0},
		{"reserved 0x3b", 0, 0, 0, 0x3b, 0},
	}
	for _, tc := range cases {
		if got := macEndAssociatedOffset(header(tc.pog, tc.sg, tc.ca, tc.li)); got != tc.want {
			t.Errorf("%s: macEndAssociatedOffset = %d, want %d", tc.name, got, tc.want)
		}
	}
	// A MAC-FRAG never has a PDU after it.
	frag := fillMACBlock([]byte{1, 1, 0, 0}, schFBlockBits)
	if got := macEndAssociatedOffset(frag); got != 0 {
		t.Errorf("MAC-FRAG: macEndAssociatedOffset = %d, want 0", got)
	}
}
