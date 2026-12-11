package phase2

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// macPDUBits builds a MAC PDU of n octets from the field positions of
// TIA-102.BBAD-A: the header octet of Figure 2 (opcode in bits 7-5, offset
// 4-2, reserved 1, P 0 of octet 0) and then one message laid out bit by bit
// from octet 1, as (start, width, value) triples numbered from the MSB of
// octet 1. Null (0x00) fills the rest. Nothing here is shared with the
// parsers or with AirMACPDUBytes.
func macPDUBits(n int, typ AirMACType, offset uint8, protected bool, fields ...macField) []byte {
	b := make([]byte, n)
	b[0] = byte(typ)<<5 | (offset&7)<<2
	if protected {
		b[0] |= 1
	}
	for _, f := range fields {
		for i := 0; i < f.width; i++ {
			if f.value>>uint(f.width-1-i)&1 != 0 {
				b[1+(f.bit+i)/8] |= 0x80 >> uint((f.bit+i)%8)
			}
		}
	}
	return b
}

// grantSignalPDU is a MAC_SIGNAL carrying one Group Voice Channel Grant
// (implicit, opcode 0x40): opcode bits 0-7, service options 8-15, channel
// ID 16-19, channel number 20-31, group 32-47, source 48-71.
func grantSignalPDU(protected bool) []byte {
	return macPDUBits(21, AirMACSignal, 7, protected,
		macField{0, 8, 0x40}, macField{8, 8, 0x00}, macField{16, 4, 0x3},
		macField{20, 12, 0x4A7}, macField{32, 16, 0xBEEF}, macField{48, 24, 0x123456})
}

// lcchStream lays one clear LCCH burst carrying pdu into an air stream the
// AirFramer locks on: a lead-in that never matches the sync, the superframe,
// and a trailing superframe so the burst is emitted.
func lcchStream(t *testing.T, pdu []byte) []uint8 {
	t.Helper()
	sf := func(mac []byte) [AirSlotsPerSuperframe]AirSlotContent {
		var s [AirSlotsPerSuperframe]AirSlotContent
		for i := range s {
			s[i] = AirSlotContent{DUID: DUIDLCCHClear, MAC: make([]byte, 21)}
		}
		if mac != nil {
			s[0].MAC = mac
		}
		return s
	}
	out := make([]uint8, 600)
	for i := range out {
		out[i] = uint8(i % 4)
	}
	for n, s := range [][AirSlotsPerSuperframe]AirSlotContent{sf(pdu), sf(nil)} {
		d, err := EncodeAirSuperframe(s, nil, uint8(n))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, d...)
	}
	return out
}

// TestProtectedMACPDUIsDiscardedOnTheControlChannel: TIA-102.BBAD-A section
// 4.3 says a receiver without the protection method shall discard a MAC PDU
// whose P bit is set. Its bytes read as a group voice grant; the control
// channel must publish nothing, yet still count the CRC-valid decode and
// refresh the lock heartbeat. The same PDU with P = 0 grants.
func TestProtectedMACPDUIsDiscardedOnTheControlChannel(t *testing.T) {
	for _, protected := range []bool{true, false} {
		bus := events.NewBus(64)
		sub := bus.Subscribe()
		clock := time.Unix(1_700_000_000, 0)
		cc := New(Options{Bus: bus, SystemName: "p2", FrequencyHz: 851_000_000,
			Now: func() time.Time { return clock }})

		cc.ProcessAir(lcchStream(t, grantSignalPDU(protected)), 0)

		var mine int
		for _, g := range countGrants(sub) {
			if g.GroupID == 0xBEEF && g.SourceID == 0x123456 {
				mine++
			}
		}
		if protected && mine != 0 {
			t.Errorf("protected PDU published %d grant(s) for group 0xBEEF", mine)
		}
		if !protected && mine != 1 {
			t.Errorf("clear PDU published %d grant(s) for group 0xBEEF, want 1", mine)
		}
		// The filler bursts are all Null fill and reach Ingest with no
		// message, so the one counted frame is the grant-carrying PDU.
		if got := cc.DecodedFrames(); got != 1 {
			t.Errorf("protected=%v: DecodedFrames = %d, want 1", protected, got)
		}
		if cc.LastActivityNano() != clock.UnixNano() {
			t.Errorf("protected=%v: lock heartbeat not refreshed", protected)
		}
		sub.Close()
		bus.Close()
	}
}

// TestProtectedMACPDUGivesNoFieldsOrMessages pins the rule at the PDU: a
// protected PDU of every type yields no messages and no fixed fields, and
// still decodes CRC-valid off the air.
func TestProtectedMACPDUGivesNoFieldsOrMessages(t *testing.T) {
	gvcu := []macField{{0, 8, 0x01}, {8, 8, 0x00}, {16, 16, 0x4EEA}, {32, 24, 315203}}
	cases := []struct {
		name string
		pdu  []byte
	}{
		{"mac_active group user", macPDUBits(18, AirMACActive, 2, true, gvcu...)},
		{"mac_signal grant", grantSignalPDU(true)[:18]},
		{"mac_ptt", macPDUBits(18, AirMACPTT, 0, true, macField{72, 8, 0x84}, macField{96, 24, 315203}, macField{120, 16, 0x4EEA})},
		{"mac_end_ptt", macPDUBits(18, AirMACEndPTT, 7, true, macField{96, 24, 315203}, macField{120, 16, 0x4EEA})},
	}
	for _, tc := range cases {
		pkt, err := EncodeAirMACPacket(4, DUIDFACCHScrambled, tc.pdu, vectorMasks(), 0)
		if err != nil {
			t.Fatal(err)
		}
		m, ok := DecodeAirMAC(AirBurst{Slot: 4, DUID: DUIDFACCHScrambled, Packet: pkt}, vectorMasks())
		if !ok {
			t.Fatalf("%s: no CRC-valid decode", tc.name)
		}
		if !m.Protected {
			t.Errorf("%s: Protected = false", tc.name)
		}
		if msgs := m.Messages(); msgs != nil {
			t.Errorf("%s: %d messages from a protected PDU", tc.name, len(msgs))
		}
		if _, ok := m.PTT(); ok {
			t.Errorf("%s: PTT fields from a protected PDU", tc.name)
		}
		if _, ok := m.EndPTT(); ok {
			t.Errorf("%s: END_PTT fields from a protected PDU", tc.name)
		}
		// The same PDU in the clear still gives what it carries.
		clear := append([]byte(nil), tc.pdu...)
		clear[0] &^= 1
		cm := AirMAC{Type: AirMACType(clear[0] >> 5), Bytes: clear}
		_, ptt := cm.PTT()
		_, end := cm.EndPTT()
		if len(cm.Messages()) == 0 && !ptt && !end {
			t.Errorf("%s: the clear PDU gives nothing either", tc.name)
		}
	}
}
