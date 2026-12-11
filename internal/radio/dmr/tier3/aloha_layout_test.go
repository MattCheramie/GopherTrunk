package tier3

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
)

// alohaOffAir is the C_ALOHA block recovered off the air from a live
// Tier III TSCC (the same block TestParseCSBKRealOffAirVectors holds to
// the CSBK CRC).
var alohaOffAir = []byte{0x99, 0x00, 0x49, 0x01, 0x16, 0x40, 0x03, 0x00, 0x00, 0x00, 0x05, 0x9f}

// TestAlohaSystemIdentityIsBits40To55 checks where ParseAloha reads the
// System Identity Code. ETSI TS 102 361-4 Table 7.19 puts it at CSBK bits
// 40-55, straight after Backoff (36-39), Reg (35) and NRand_Wait (31-34).
// The test reads those bits out of the off-air block itself, so it shares
// nothing with the parser.
func TestAlohaSystemIdentityIsBits40To55(t *testing.T) {
	csbk, err := ParseCSBK(alohaOffAir)
	if err != nil {
		t.Fatalf("ParseCSBK: %v", err)
	}
	field := func(first, n int) uint32 {
		var v uint32
		for i := first; i < first+n; i++ {
			v = v<<1 | uint32(alohaOffAir[i/8]>>(7-i%8))&1
		}
		return v
	}
	a := ParseAloha(csbk.Payload)
	if want := uint16(field(40, 16)); a.SystemID != want {
		t.Errorf("SystemID = %#04x, want bits 40-55 = %#04x", a.SystemID, want)
	}
	if a.SystemID != 0x4003 {
		t.Errorf("SystemID = %#04x, want 0x4003", a.SystemID)
	}
	// The rest of the table, each field read from its own bits.
	want := Aloha{
		TSCCAS:           field(17, 1) == 1,
		SiteTSSync:       field(18, 1) == 1,
		Version:          uint8(field(19, 3)),
		OffsetTiming:     field(22, 1) == 1,
		ActiveConnection: field(23, 1) == 1,
		Mask:             uint8(field(24, 5)),
		ServiceFunction:  uint8(field(29, 2)),
		NRandWait:        uint8(field(31, 4)),
		Reg:              field(35, 1) == 1,
		Backoff:          uint8(field(36, 4)),
		SystemID:         uint16(field(40, 16)),
		MSAddress:        field(56, 24),
	}
	if a != want {
		t.Errorf("ParseAloha = %+v, want %+v", a, want)
	}
	// And the values this block carries, worked out by hand.
	if a.Version != 2 || a.NRandWait != 8 || !a.Reg || a.Backoff != 6 || !a.TSCCAS || !a.ActiveConnection {
		t.Errorf("ParseAloha = %+v, want version 2, NRand_Wait 8, Reg set, backoff 6, TSCCAS and Active_Connection set", a)
	}
	if got := a.Payload(); got != csbk.Payload {
		t.Errorf("Payload() = % x, want % x", got, csbk.Payload)
	}
}

// TestAlohaLockIgnoresBackoffAndReg: two Aloha beacons from one site that
// differ only in Backoff and Reg are the same system. The lock must be
// published once, with the same system identity.
func TestAlohaLockIgnoresBackoffAndReg(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	busy := append([]byte(nil), alohaOffAir...)
	// Bits 35 (Reg) and 36-39 (Backoff) are the low five bits of octet 4.
	// The off-air block has Reg = 1, Backoff = 6; make it Reg = 0,
	// Backoff = 9.
	busy[4] = busy[4]&0xE0 | 0x09
	fixCSBKCRC(busy)

	cc := NewControlChannel(bus, nil, 440_562_500)
	for _, block := range [][]byte{alohaOffAir, busy, alohaOffAir} {
		c, err := ParseCSBK(block)
		if err != nil {
			t.Fatalf("ParseCSBK: %v", err)
		}
		cc.IngestBurst(burstWithCSBK(c), dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})
	}

	var locks []LockState
	for done := false; !done; {
		select {
		case ev := <-sub.C:
			if ev.Kind == events.KindCCLocked {
				locks = append(locks, ev.Payload.(LockState))
			}
		case <-time.After(100 * time.Millisecond):
			done = true
		}
	}
	if len(locks) != 1 {
		t.Fatalf("cc.locked published %d times (%+v), want once", len(locks), locks)
	}
	if locks[0].SystemID != 0x4003 {
		t.Errorf("locked SystemID = %#04x, want 0x4003", locks[0].SystemID)
	}
}

// fixCSBKCRC rewrites the CRC of a 12-octet CSBK block after an edit.
func fixCSBKCRC(block []byte) {
	c := CSBK{LB: block[0]&0x80 != 0, PF: block[0]&0x40 != 0, Opcode: CSBKOpcode(block[0] & 0x3F), FID: block[1]}
	copy(c.Payload[:], block[2:10])
	copy(block, AssembleCSBK(c))
}
