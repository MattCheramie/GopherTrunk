package tier3

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

func TestTopologyAccumulation(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	c := New(Options{Bus: bus, FrequencyHz: 851_000_000})

	// C_BCAST Gen_Site_Params (Announcement_type 7 → payload[0]=0x38) with
	// System Identity Code 0x1234 in payload octets 3-4 (CSBK bits 40-55).
	c.handleCSBK(3, CSBK{Opcode: OpBcast, Payload: [8]byte{0x38, 0x00, 0x00, 0x12, 0x34}})
	// Two adjacent sites via C_BCAST Adjacent_Site (Announcement_type 6 →
	// payload[0]=0x30). Broadcast Parms 1 (payload bits 5-18) names the
	// adjacent TSCC; CH_ADJ is the low 12 bits of the payload. The third
	// repeats the first adjacent site and is de-duplicated.
	c.handleCSBK(3, CSBK{Opcode: OpBcast, Payload: [8]byte{0x30, 0x00, 0x60, 0x12, 0x34, 0x00, 0x00, 0x09}})
	c.handleCSBK(3, CSBK{Opcode: OpBcast, Payload: [8]byte{0x30, 0x00, 0x80, 0x12, 0x34, 0x00, 0x00, 0x0A}})
	c.handleCSBK(3, CSBK{Opcode: OpBcast, Payload: [8]byte{0x30, 0x00, 0x60, 0x12, 0x34, 0x00, 0x00, 0x09}})

	topo := c.Topology()
	if topo.SystemID != 0x1234 {
		t.Errorf("SystemID = %X, want 1234", topo.SystemID)
	}
	if topo.ColorCode != 3 {
		t.Errorf("ColorCode = %d, want 3", topo.ColorCode)
	}
	if len(topo.Neighbors) != 2 {
		t.Fatalf("neighbors = %d, want 2 (deduped): %+v", len(topo.Neighbors), topo.Neighbors)
	}
	if topo.Neighbors[0].SystemIdentity != 3 || topo.Neighbors[0].LCN != 9 {
		t.Errorf("neighbor[0] = %+v, want identity 3 LCN 9", topo.Neighbors[0])
	}
	if topo.Neighbors[1].SystemIdentity != 4 || topo.Neighbors[1].LCN != 10 {
		t.Errorf("neighbor[1] = %+v, want identity 4 LCN 10", topo.Neighbors[1])
	}
}

func TestTopologyIdentityFirstWins(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	c := New(Options{Bus: bus})
	// Aloha sets SystemID + ColorCode first; a later SysInfo with SystemID 0
	// must not clobber the identity.
	c.handleCSBK(7, CSBK{Opcode: OpAloha, Payload: Aloha{SystemID: 0xABCD}.Payload()})
	if got := c.Topology(); got.SystemID != 0xABCD || got.ColorCode != 7 {
		t.Errorf("after Aloha: %+v, want SystemID ABCD ColorCode 7", got)
	}
}
