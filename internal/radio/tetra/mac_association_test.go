package tetra

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// PDU association (EN 300 392-2 §23.4.2.3): one MAC block may carry several
// MAC PDUs, each starting where the previous one's length indication ends, the
// block closed by a Null PDU or fill bits. ingestMAC used to handle the first
// PDU and return, dropping any grant or release in the PDUs after it.

// schFBlockBits is the SCH/F type-1 block size (268 bits, §8.3.1.4.5), the block these
// tests associate PDUs in.
const schFBlockBits = 268

// padMACResource fill-pads a built MAC-RESOURCE to the octet length its
// length indication states (§23.4.3.2: a '1' after the TM-SDU, then '0's),
// setting the fill-bit indication, then stamps that length — the shape a BS
// sends for a PDU that is not the last in its block.
func padMACResource(pdu []byte) []byte {
	if len(pdu)%8 != 0 {
		pdu[2] = 1 // fill-bit indication
		pdu = append(pdu, 1)
		for len(pdu)%8 != 0 {
			pdu = append(pdu, 0)
		}
	}
	return stampMACResourceLength(pdu)
}

// macNullPDU is the 16-bit downlink Null PDU (§21.4.3.1: address type 000,
// length indication 000010 with Y2 = 1).
func macNullPDU() []byte {
	w := &cmceBitWriter{}
	w.u(uint64(MACPDUResource), 2)
	w.u(0, 5) // fill, grant position, encryption mode, random access
	w.u(2, 6) // length indication: 2 octets
	w.u(uint64(addrNull), 3)
	return w.bits
}

// fillMACBlock completes a MAC block with fill bits ('1' then '0's).
func fillMACBlock(block []byte, size int) []byte {
	if len(block) < size {
		block = append(block, 1)
	}
	for len(block) < size {
		block = append(block, 0)
	}
	return block
}

// associatedBlock lays PDUs back to back and closes the SCH/F block with a
// Null PDU and fill bits, as Figure 23.8 draws it.
func associatedBlock(t *testing.T, pdus ...[]byte) []byte {
	t.Helper()
	var block []byte
	for _, p := range pdus {
		block = append(block, p...)
	}
	if schFBlockBits-len(block) >= macNullPDUBits {
		block = append(block, macNullPDU()...)
	}
	if len(block) > schFBlockBits {
		t.Fatalf("associated PDUs are %d bits, more than an SCH/F block", len(block))
	}
	return fillMACBlock(block, schFBlockBits)
}

func newAssociationCC(t *testing.T) (*ControlChannel, *events.Subscription) {
	t.Helper()
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	sub := bus.Subscribe()
	t.Cleanup(sub.Close)
	return New(Options{Bus: bus, SystemName: "Sys", FrequencyHz: 467_913_000}), sub
}

func grantGroups(sub *events.Subscription) map[uint32]bool {
	groups := map[uint32]bool{}
	for _, g := range collectGrants(sub) {
		groups[g.GroupID] = true
	}
	return groups
}

const (
	assocGroupA = 0x0F5670
	assocGroupB = 0x0F5680
)

// TestIngestMACHandlesAssociatedChannelAllocation: a MAC block carrying two
// MAC-RESOURCE grants (D-SETUP for two groups) publishes both. Fails against
// the single-PDU ingestMAC, which publishes only the first.
func TestIngestMACHandlesAssociatedChannelAllocation(t *testing.T) {
	cc, sub := newAssociationCC(t)
	first := padMACResource(macResourceGrant(assocGroupA, 2716, assignTS4, cmceSetupTMSDU(0x1234)))
	second := padMACResource(macResourceGrant(assocGroupB, 2717, assignTS3, cmceSetupTMSDU(0x1235)))
	cc.ingestMAC(associatedBlock(t, first, second))

	groups := grantGroups(sub)
	if !groups[assocGroupA] {
		t.Error("no grant for the first PDU's group")
	}
	if !groups[assocGroupB] {
		t.Error("no grant for the group in the associated second MAC-RESOURCE (PDU association dropped)")
	}
}

// TestIngestMACHandlesAssociatedRelease: a D-RELEASE in a MAC-RESOURCE that
// follows another PDU in the same block reaches CMCE. Fails against the
// single-PDU ingestMAC.
func TestIngestMACHandlesAssociatedRelease(t *testing.T) {
	cc, sub := newAssociationCC(t)
	first := padMACResource(macResourceGrant(assocGroupA, 2716, assignTS4, cmceSetupTMSDU(0x1234)))
	second := padMACResource(macResourceGrant(assocGroupB, 2717, assignTS3, cmceReleaseTMSDU(0x0777, 13)))
	cc.ingestMAC(associatedBlock(t, first, second))

	counts := drainKinds(sub)
	if counts[events.KindGrant] != 1 {
		t.Errorf("published %d grants, want 1 (the D-SETUP; the D-RELEASE's allocation is reclaimed)", counts[events.KindGrant])
	}
	if counts[events.KindCallRelease] != 1 {
		t.Errorf("published %d releases, want 1 from the associated D-RELEASE", counts[events.KindCallRelease])
	}
}

// TestIngestMACAssociationStopRules: the walk continues only across a
// boundary a valid length indication proves, and only into a well-formed
// MAC-RESOURCE. In each case a grant-bearing MAC-RESOURCE for group B sits
// where a naive walk would find it, and must not be published.
func TestIngestMACAssociationStopRules(t *testing.T) {
	first := func() []byte {
		return padMACResource(macResourceGrant(assocGroupA, 2716, assignTS4, cmceSetupTMSDU(0x1234)))
	}
	second := func() []byte {
		return padMACResource(macResourceGrant(assocGroupB, 2717, assignTS3, cmceSetupTMSDU(0x1235)))
	}
	setLI := func(pdu []byte, li uint8) []byte {
		for i := 0; i < 6; i++ {
			pdu[7+i] = (li >> (5 - i)) & 1
		}
		return pdu
	}
	cases := []struct {
		name  string
		block func(t *testing.T) []byte
	}{
		{"fill bits after the first PDU", func(t *testing.T) []byte {
			// The BS filled the block instead of sending a Null PDU; the
			// grant bits after the fill run are never reached.
			b := fillMACBlock(first(), schFBlockBits-len(second()))
			return append(b, second()...)
		}},
		{"null PDU after the first PDU", func(t *testing.T) []byte {
			// No PDU follows a Null PDU in its block (§21.4.3.1).
			b := append(first(), macNullPDU()...)
			b = append(b, second()...)
			return fillMACBlock(b, schFBlockBits)
		}},
		{"second PDU length runs past the block", func(t *testing.T) []byte {
			b := append(first(), setLI(second(), 0x3a)...) // 464 bits
			return fillMACBlock(b, schFBlockBits)
		}},
		{"second PDU reserved length", func(t *testing.T) []byte {
			return associatedBlock(t, first(), setLI(second(), 0x3b))
		}},
		{"first PDU second-half-stolen marker", func(t *testing.T) []byte {
			return associatedBlock(t, setLI(first(), macLenSecondStolen), second())
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cc, sub := newAssociationCC(t)
			cc.ingestMAC(tc.block(t))
			if grantGroups(sub)[assocGroupB] {
				t.Error("published a grant from bits past a boundary the walk must not cross")
			}
		})
	}
}

// TestAssociatedPDUOffset pins where a complete MAC-RESOURCE lets the walk
// continue: at its length indication, only when that is a real length
// (Table 21.55), covers the header parsed before it, and leaves at least a
// downlink Null PDU's 16 bits (§23.4.2.3 b).
func TestAssociatedPDUOffset(t *testing.T) {
	cases := []struct {
		name   string
		li     uint8
		header int
		want   int
	}{
		{"valid length", 14, 69, 112},
		{"20 bits left", 31, 69, 248},
		{"12 bits left is fill", 32, 69, 0},
		{"length ends the block", 33, 69, 0},
		// The real-air case: an SSI+event-label header (at least 53 bits)
		// under a 6-octet length indication — the length is not this
		// header's, so the bits after 48 are not a PDU boundary.
		{"shorter than its own header", 6, 53, 0},
		{"reserved 0", 0, 29, 0},
		{"reserved 0x3b", 0x3b, 29, 0},
		{"second half slot stolen", macLenSecondStolen, 29, 0},
		{"start of fragmentation", macLenStartFragment, 29, 0},
	}
	for _, tc := range cases {
		m := MACResource{LengthInd: tc.li, TMSDUBitOffset: tc.header}
		if got := associatedPDUOffset(m, schFBlockBits); got != tc.want {
			t.Errorf("%s: associatedPDUOffset(li=%#x, header=%d) = %d, want %d", tc.name, tc.li, tc.header, got, tc.want)
		}
	}
}
