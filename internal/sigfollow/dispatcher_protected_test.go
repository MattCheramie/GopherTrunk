package sigfollow

import (
	"testing"

	p25p2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// rawMACPDU builds an n-octet MAC PDU with the header octet of
// TIA-102.BBAD-A Figure 2 (opcode bits 7-5, offset 4-2, reserved 1, P 0)
// and body copied in after it; Null (0x00) fills the rest. It does not use
// the encoder's PDU builders.
func rawMACPDU(n int, typ p25p2.AirMACType, offset uint8, protected bool, body []byte) []byte {
	b := make([]byte, n)
	b[0] = byte(typ)<<5 | (offset&7)<<2
	if protected {
		b[0] |= 1
	}
	copy(b[1:], body)
	return b
}

// TestDispatcherDiscardsProtectedMACPDUs: on a traffic channel a protected
// MAC PDU (P = 1, TIA-102.BBAD-A section 4.3) must not name a talker, set
// the call's encryption sync or end the transmission, whatever its bytes
// read as. It still counts as a decoded burst. The same PDUs with P = 0
// drive the hooks as before.
func TestDispatcherDiscardsProtectedMACPDUs(t *testing.T) {
	masks := p25p2.NewAirMasks(testSeed)
	// MAC_PTT fixed fields: MI octets 1-9, ALGID 10, KID 11-12, source
	// 13-15, group 16-17.
	ptt := make([]byte, 17)
	ptt[9] = 0x84
	ptt[12], ptt[13], ptt[14] = 0x04, 0xCF, 0x43
	ptt[15], ptt[16] = 0x4E, 0xEA
	// MAC_END_PTT: source 13-15, group 16-17.
	end := make([]byte, 17)
	end[12], end[13], end[14] = 0x04, 0xCF, 0x43
	end[15], end[16] = 0x4E, 0xEA

	for _, protected := range []bool{true, false} {
		sf := voiceSlots()
		sf[4] = p25p2.AirSlotContent{DUID: p25p2.DUIDSACCHScrambled,
			MAC: rawMACPDU(21, p25p2.AirMACActive, 0, protected, gvcuMsg(315203, 0x4EEA))}
		sf[6] = p25p2.AirSlotContent{DUID: p25p2.DUIDFACCHScrambled,
			MAC: rawMACPDU(18, p25p2.AirMACPTT, 0, protected, ptt)}
		sf[8] = p25p2.AirSlotContent{DUID: p25p2.DUIDFACCHScrambled,
			MAC: rawMACPDU(18, p25p2.AirMACEndPTT, 7, protected, end)}

		var srcCalls, encCalls, endCalls int
		d := NewMACDispatcher(MACDispatcherOptions{
			Log: quietLog(), System: "TestSys", Serial: "tap-0",
			OnCallSource:      func(p25p2.GroupVoiceChannelUser) { srcCalls++ },
			OnCallEncryption:  func(p25p2.EncryptionSync) { encCalls++ },
			OnTransmissionEnd: func() { endCalls++ },
		})
		sig, dec := d.DispatchAir(airBursts(t, masks, sf), masks)
		if sig != 3 || dec != 3 {
			t.Errorf("protected=%v: DispatchAir = %d signalling / %d decoded, want 3/3", protected, sig, dec)
		}
		if protected {
			if srcCalls != 0 || encCalls != 0 || endCalls != 0 {
				t.Errorf("protected PDUs drove hooks: source %d, encryption %d, end %d; want none",
					srcCalls, encCalls, endCalls)
			}
			continue
		}
		// Clear: the group user and MAC_PTT each name the talker, MAC_PTT
		// sets the encryption sync, MAC_END_PTT ends the transmission.
		if srcCalls != 2 || encCalls != 1 || endCalls != 1 {
			t.Errorf("clear PDUs: source %d, encryption %d, end %d; want 2/1/1", srcCalls, encCalls, endCalls)
		}
	}
}
