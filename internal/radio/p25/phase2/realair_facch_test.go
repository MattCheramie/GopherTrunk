package phase2

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// Real-air P25 Phase 2 traffic-channel bursts from a second system (WACN
// BEE00, system 1FC, NAC 1F0), contributed with PR #1154 together with
// SDRTrunk's decode of the same bursts. The MMR fixture (realair_mmr_test.go)
// is an idle channel and pins only the SACCH; these pin the FACCH layout, an
// I-ISCH, MAC_IDLE, MAC_ACTIVE with a talker, MAC_PTT and a Motorola regroup
// pair, on a call in progress. Each row is one 180-dibit timeslot packet as the receiver
// emitted it (ISCH + body), its timeslot in the superframe, and the PDU
// SDRTrunk printed for it (18 bytes, then the CRC-12 it carried).
var realAirFACCH = []struct {
	name   string
	slot   int
	packet string
	pdu    string
}{
	{"null information", 3,
		"111311311113331333332131031010312223220302233213301032330102331121213102023321221130003233" +
			"333111113131331133112110301201210220202001312332121323132300211012222113220212330031033002",
		"7C0000000000000000000000000000000000CA70"},
	{"talker + adjacent site 42", 4,
		"010113022121302220102212010223231102303300213210211012232101020201120112201023223222302113" +
			"333111113131331133111313332302301101312001212331033223312311000310213201011003310232313302",
		"9C0104561E0D06DD7C0031FC012A1480700022C0"},
	{"talker + adjacent site 41", 6,
		"111311311113331333332210120130220222333030230313011102320101320123223231113320110232103003" +
			"333111113131331133112103020131131203310131213131003323012022322320002233323213322031100032",
		"9C0104561E0D06DD7C0031FC012900F5700063B0"},
}

func TestRealAirFACCHDecodesToSDRTrunksBytes(t *testing.T) {
	masks := NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x1FC, 0x1F0))
	for _, v := range realAirFACCH {
		pkt := make([]uint8, len(v.packet))
		for i, c := range v.packet {
			pkt[i] = uint8(c - '0')
		}
		if len(pkt) != AirPacketDibits {
			t.Fatalf("%s: %d dibits", v.name, len(pkt))
		}
		want, _ := hex.DecodeString(v.pdu)
		if d := packetDUID(pkt); d != DUIDFACCHScrambled {
			t.Errorf("%s: DUID %v, want the scrambled FACCH", v.name, d)
		}
		// Timeslots 2, 3, 6, 7, 10, 11 open with the S-ISCH; the others with
		// an I-ISCH that names the timeslot.
		if w := ischWordAt(pkt); v.slot%4 >= 2 {
			if w != SISCHSync {
				t.Errorf("%s: timeslot %d opens with %010x, want the S-ISCH", v.name, v.slot, w)
			}
		} else if ii, errs, ok := DecodeIISCH(w); !ok || errs != 0 || ii.Slot() != v.slot {
			t.Errorf("%s: I-ISCH names timeslot %d (errs %d, ok %v), want %d", v.name, ii.Slot(), errs, ok, v.slot)
		}
		// The scrambling mask depends on the timeslot: the burst decodes at
		// its own timeslot and at no other.
		for s := 0; s < AirSlotsPerSuperframe; s++ {
			b := AirBurst{Slot: s, LogicalChannel: AirSlotLogicalChannel(s), DUID: DUIDFACCHScrambled, Packet: pkt}
			m, ok := DecodeAirMAC(b, masks)
			if s != v.slot {
				if ok {
					t.Errorf("%s: also decodes as timeslot %d", v.name, s)
				}
				continue
			}
			if !ok {
				t.Errorf("%s: did not decode", v.name)
				continue
			}
			if !bytes.Equal(m.Bytes, want[:18]) || m.Corrected != 0 {
				t.Errorf("%s: PDU %X (%d corrected), SDRTrunk %X", v.name, m.Bytes, m.Corrected, want[:18])
			}
		}
	}
}

// The PDUs SDRTrunk printed for that call, through the CRC and the message
// walk. The last one is the real-air evidence on octet 2 of Motorola opcode
// 0x80: it is 0x00 on a message that is 8 octets long, so it is not a length
// there, while octet 2 of the 0x85 after it is 0x09 = that message's length.
func TestRealAirFACCHMessages(t *testing.T) {
	type msg struct {
		op      Opcode
		mfid    uint8
		payload string
	}
	for _, v := range []struct {
		pdu  string
		typ  AirMACType
		msgs []msg
	}{
		{"7C0000000000000000000000000000000000CA70", AirMACIdle, nil},
		{"9C0104561E0D06DD7C0031FC012A1480700022C0", AirMACActive, []msg{
			{0x01, MFIDStandard, "04561E0D06DD"},     // group voice channel user: group 0x561E, source 0x0D06DD
			{0x7C, MFIDStandard, "0031FC012A148070"}, // adjacent status broadcast, site 0x2A
		}},
		{"240000000000000000008000000D06DD561EE940", AirMACPTT, nil},
		{"9C809000CBAB262590859009B26A6F38E1C0DD90", AirMACActive, []msg{
			{0x80, 0x90, "00CBAB262590"},   // 8 octets with opcode and MFID; octet 2 = 0x00
			{0x85, 0x90, "09B26A6F38E1C0"}, // 9 octets; octet 2 = 0x09
		}},
	} {
		raw, _ := hex.DecodeString(v.pdu)
		bits := framing.UnpackBitsMSB(raw, 156)
		if got, carried := airCRC12(bits[:144]), uint16(airBitsValue(bits[144:156])); got != carried {
			t.Errorf("%s: CRC-12 %03X, carried %03X", v.pdu, got, carried)
		}
		m := AirMAC{Channel: AirFACCH, Type: AirMACType(raw[0] >> 5), Offset: raw[0] >> 2 & 7, Bytes: raw[:18]}
		if m.Type != v.typ {
			t.Errorf("%s: type %v, want %v", v.pdu, m.Type, v.typ)
		}
		if v.typ == AirMACPTT {
			p, ok := m.PTT()
			if !ok || p.Source != 0x0D06DD || p.Group != 0x561E || p.Encryption.AlgorithmID != 0x80 || p.Encryption.KeyID != 0 {
				t.Errorf("%s: MAC_PTT %+v (ok %v), want source 0D06DD group 561E, unencrypted", v.pdu, p, ok)
			}
			continue
		}
		var got []msg
		for _, p := range m.Messages() {
			if p.Opcode == 0 && len(v.msgs) == 0 {
				continue // null information fills an idle PDU
			}
			got = append(got, msg{p.Opcode, p.MFID, hex.EncodeToString(p.Payload)})
		}
		if len(got) != len(v.msgs) {
			t.Errorf("%s: %d messages %+v, want %d", v.pdu, len(got), got, len(v.msgs))
			continue
		}
		for i, w := range v.msgs {
			wantPayload, _ := hex.DecodeString(w.payload)
			gotPayload, _ := hex.DecodeString(got[i].payload)
			if got[i].op != w.op || got[i].mfid != w.mfid || !bytes.Equal(gotPayload, wantPayload) {
				t.Errorf("%s: message %d = opcode %02X mfid %02X %s, want %02X %02X %s",
					v.pdu, i, uint8(got[i].op), got[i].mfid, got[i].payload, uint8(w.op), w.mfid, w.payload)
			}
		}
	}
}
