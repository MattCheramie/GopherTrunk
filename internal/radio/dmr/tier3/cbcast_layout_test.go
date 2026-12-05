package tier3

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// csbkField reads n bits starting at bit start of a 96-bit CSBK block,
// counting bit 0 as the most significant bit of the first octet (LB), the
// numbering ETSI TS 102 361-4 Table 7.20 uses. It shares nothing with the
// parsers under test.
func csbkField(block []byte, start, n int) uint32 {
	var v uint32
	for i := start; i < start+n; i++ {
		v = v<<1 | uint32(block[i/8]>>(7-uint(i%8))&1)
	}
	return v
}

// csbkSetField writes the low n bits of v at bit start of a CSBK block,
// with the same numbering as csbkField.
func csbkSetField(block []byte, start, n int, v uint32) {
	for i := 0; i < n; i++ {
		bit := start + i
		mask := byte(1) << (7 - uint(bit%8))
		if v>>(uint(n-1-i))&1 != 0 {
			block[bit/8] |= mask
		} else {
			block[bit/8] &^= mask
		}
	}
}

// TestParseGenSiteParamsRealOffAir pins ParseGenSiteParams to the off-air
// Gen_Site_Params block in TestParseCSBKRealOffAirVectors. Expected values
// are read from the block at the positions of Table 7.20 and Table 7.80:
// Reg at bit 35, Backoff at 36-39, System Identity Code at 40-55, Current
// Site Information at 56-63 (Hibernating_Flag is its second bit, 7.2.40)
// and Network Information at 72-79 (its first bit, 7.2.41). The same site's
// C_ALOHA carries the same System Identity Code, 0x4015, at bits 40-55.
func TestParseGenSiteParamsRealOffAir(t *testing.T) {
	block := []byte{0xa8, 0x00, 0x3a, 0x00, 0xb1, 0x40, 0x15, 0x00, 0x00, 0x80, 0x83, 0x86}
	csbk, err := ParseCSBK(block)
	if err != nil {
		t.Fatalf("ParseCSBK: %v", err)
	}
	if got := csbkField(block, 16, 5); got != uint32(AnncGenSiteParms) {
		t.Fatalf("Announcement_type = %d, want %d", got, AnncGenSiteParms)
	}
	b := ParseBroadcast(csbk.Payload)
	if b.Type != AnncGenSiteParms {
		t.Fatalf("ParseBroadcast type = %d, want %d", b.Type, AnncGenSiteParms)
	}
	gs := ParseGenSiteParams(b.Payload)

	if want := uint16(csbkField(block, 40, 16)); gs.SystemIdentityCode != want || want != 0x4015 {
		t.Errorf("SystemIdentityCode = %#04x, want %#04x (bits 40-55; 0x4015)", gs.SystemIdentityCode, want)
	}
	if want := csbkField(block, 35, 1) == 1; gs.Reg != want || !want {
		t.Errorf("Reg = %v, want %v (bit 35)", gs.Reg, want)
	}
	if want := uint8(csbkField(block, 36, 4)); gs.Backoff != want || want != 1 {
		t.Errorf("Backoff = %d, want %d (bits 36-39)", gs.Backoff, want)
	}
	if want := csbkField(block, 57, 1) == 1; gs.Hibernating != want || want {
		t.Errorf("Hibernating = %v, want %v (bit 57)", gs.Hibernating, want)
	}
	if want := csbkField(block, 72, 1) == 1; gs.RegWithoutTGSubscription != want || !want {
		t.Errorf("RegWithoutTGSubscription = %v, want %v (bit 72)", gs.RegWithoutTGSubscription, want)
	}

	// Through the control channel the announcement sets the topology's
	// identity to the System Identity Code.
	bus := events.NewBus(8)
	defer bus.Close()
	c := New(Options{Bus: bus})
	c.handleCSBK(1, csbk)
	if got := c.Topology().SystemID; got != 0x4015 {
		t.Errorf("topology SystemID = %#04x, want 0x4015", got)
	}
}

// TestParseBroadcastCommonFieldsRealOffAir checks the field every C_BCAST
// shares on the second off-air block (CallTimer_Parms): its System
// Identity Code at bits 40-55 is the same 0x4015 as the Gen_Site_Params
// block, so both announcements name the site the same way.
func TestParseBroadcastCommonFieldsRealOffAir(t *testing.T) {
	block := []byte{0xa8, 0x00, 0x0f, 0xff, 0xf1, 0x40, 0x15, 0xff, 0xff, 0xff, 0x01, 0x61}
	csbk, err := ParseCSBK(block)
	if err != nil {
		t.Fatalf("ParseCSBK: %v", err)
	}
	if got := csbkField(block, 16, 5); got != uint32(AnncCallTimerParms) {
		t.Fatalf("Announcement_type = %d, want %d", got, AnncCallTimerParms)
	}
	// The common fields sit at the same positions in every announcement
	// type, so the Gen_Site_Params parser reads them here too.
	gs := ParseGenSiteParams(csbk.Payload)
	if want := uint16(csbkField(block, 40, 16)); gs.SystemIdentityCode != want || want != 0x4015 {
		t.Errorf("SystemIdentityCode = %#04x, want %#04x (bits 40-55; 0x4015)", gs.SystemIdentityCode, want)
	}
	if want := uint8(csbkField(block, 36, 4)); gs.Backoff != want {
		t.Errorf("Backoff = %d, want %d (bits 36-39)", gs.Backoff, want)
	}
}

// adjacentSiteBlock builds a C_BCAST Adjacent_Site CSBK block from the bit
// positions of Table 7.20 and Table 7.79. Test-only and independent of the
// parser. The CRC is left zero; the parser under test reads the payload.
func adjacentSiteBlock(neighborID14 uint32, reg bool, backoff uint32, sysCode uint32,
	acValid, ac bool, confPri, adjPri, lcn uint32) []byte {
	block := make([]byte, 12)
	b := func(v bool) uint32 {
		if v {
			return 1
		}
		return 0
	}
	csbkSetField(block, 0, 1, 1)                         // LB
	csbkSetField(block, 2, 6, 0x28)                      // CSBKO = C_BCAST
	csbkSetField(block, 8, 8, 0)                         // FID
	csbkSetField(block, 16, 5, uint32(AnncAdjacentSite)) // Announcement_type
	csbkSetField(block, 21, 14, neighborID14)            // Broadcast Parms 1
	csbkSetField(block, 35, 1, b(reg))
	csbkSetField(block, 36, 4, backoff)
	csbkSetField(block, 40, 16, sysCode)
	csbkSetField(block, 56, 1, b(acValid))
	csbkSetField(block, 57, 1, b(ac))
	csbkSetField(block, 58, 3, confPri)
	csbkSetField(block, 61, 3, adjPri)
	csbkSetField(block, 64, 4, 0) // reserved
	csbkSetField(block, 68, 12, lcn)
	return block
}

// TestParseAdjacentSiteTable779 pins ParseAdjacentSite to the bit
// positions of Table 7.79.
func TestParseAdjacentSiteTable779(t *testing.T) {
	block := adjacentSiteBlock(0x2A5C, true, 0x9, 0x4015, true, false, 5, 2, 0x9A7)
	var payload [8]byte
	copy(payload[:], block[2:10])

	b := ParseBroadcast(payload)
	if b.Type != AnncAdjacentSite {
		t.Fatalf("ParseBroadcast type = %d, want %d", b.Type, AnncAdjacentSite)
	}
	got := ParseAdjacentSite(b.Payload)
	want := AdjacentSiteStatus{
		NeighborSystemIdentity: 0x2A5C,
		Reg:                    true,
		Backoff:                0x9,
		SystemIdentityCode:     0x4015,
		ActiveConnectionValid:  true,
		ActiveConnection:       false,
		ConfirmedPriority:      5,
		AdjacentPriority:       2,
		LCN:                    0x9A7,
	}
	if got != want {
		t.Errorf("ParseAdjacentSite =\n  %+v\nwant\n  %+v", got, want)
	}

	// Every field at its extreme: no field bleeds into its neighbor.
	block = adjacentSiteBlock(0x3FFF, false, 0, 0, false, true, 0, 7, 0xFFF)
	copy(payload[:], block[2:10])
	got = ParseAdjacentSite(payload)
	want = AdjacentSiteStatus{
		NeighborSystemIdentity: 0x3FFF,
		ActiveConnection:       true,
		AdjacentPriority:       7,
		LCN:                    0xFFF,
	}
	if got != want {
		t.Errorf("ParseAdjacentSite (extremes) =\n  %+v\nwant\n  %+v", got, want)
	}
}

// TestAdjacentSitesKeptPerNeighbor feeds two Adjacent_Site announcements
// from the same serving TSCC. Each names a different adjacent site, so the
// topology keeps both even though the System Identity Code at bits 40-55
// (the sender's own) is the same in both.
func TestAdjacentSitesKeptPerNeighbor(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	c := New(Options{Bus: bus})
	for _, blk := range [][]byte{
		adjacentSiteBlock(0x0101, false, 1, 0x4015, false, false, 0, 0, 17),
		adjacentSiteBlock(0x0102, false, 1, 0x4015, false, false, 0, 0, 33),
	} {
		var p [8]byte
		copy(p[:], blk[2:10])
		c.handleCSBK(1, CSBK{Opcode: OpBcast, Payload: p})
	}
	n := c.Topology().Neighbors
	if len(n) != 2 {
		t.Fatalf("neighbors = %+v, want 2", n)
	}
	if n[0].SystemIdentity != 0x0101 || n[0].LCN != 17 || n[1].SystemIdentity != 0x0102 || n[1].LCN != 33 {
		t.Errorf("neighbors = %+v, want 0x101/LCN 17 and 0x102/LCN 33", n)
	}
}
