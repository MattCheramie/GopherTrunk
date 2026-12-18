package phase1

import "testing"

// idenUpTxOffsetCases are 9-bit Transmit Offset field values for IDEN_UP
// (opcode 0x3D) with the offset TIA-102.AABC-D 2.3.35 assigns them: bit 8
// is the high/low flag (0 = SU transmit below SU receive, Sign = -1;
// 1 = above, Sign = +1) and bits 7-0 are the magnitude in 250 kHz units.
var idenUpTxOffsetCases = []struct {
	name   string
	raw    uint64
	wantHz int64
}{
	// The 800 MHz example of AABC-D Annex F: %010110100, 45 MHz below.
	{"800MHz_minus45", 0x0B4, -45_000_000},
	{"plus30", 0x178, 30_000_000},
	{"same_frequency", 0x000, 0},
	// $100 is reserved for "no transmit offset" (explicit channels only).
	{"no_offset", 0x100, 0},
	{"largest_below", 0x0FF, -63_750_000},
	{"largest_above", 0x1FF, 63_750_000},
}

// idenUpPayload builds an IDEN_UP payload from the field positions of
// AABC-D Figure 6.2.9-1 (TSBK bits: Identifier 16-19, BW 20-28, Transmit
// Offset 29-37, Channel Spacing 38-47, Base Frequency 48-79), sharing
// nothing with the parser or AssembleIdentifierUpdate. Values follow the
// Annex F example: identifier 0, BW $64, spacing $32, base 170,201,250.
func idenUpPayload(rawOffset uint64) [8]byte {
	return tsbkBits(
		[3]uint64{16, 4, 0},
		[3]uint64{20, 9, 0x64},
		[3]uint64{29, 9, rawOffset},
		[3]uint64{38, 10, 0x32},
		[3]uint64{48, 32, 170_201_250},
	)
}

// TestIdentifierUpdateTxOffsetIsSignMagnitude pins ParseIdentifierUpdate
// to the standard's sign/magnitude Transmit Offset. The old two's
// complement read gave +45 MHz for 0x0B4 and -34 MHz for 0x178.
func TestIdentifierUpdateTxOffsetIsSignMagnitude(t *testing.T) {
	for _, tc := range idenUpTxOffsetCases {
		t.Run(tc.name, func(t *testing.T) {
			u := ParseIdentifierUpdate(idenUpPayload(tc.raw))
			if u.TxOffsetHz != tc.wantHz {
				t.Errorf("raw %#03x: TxOffsetHz = %d, want %d", tc.raw, u.TxOffsetHz, tc.wantHz)
			}
			want := IdentifierUpdate{ChannelID: 0, BandwidthHz: 12_500, SpacingHz: 6_250, TxOffsetHz: tc.wantHz, BaseHz: 851_006_250}
			if u != want {
				t.Errorf("raw %#03x: got %+v, want %+v", tc.raw, u, want)
			}
		})
	}
}

// TestAssembleIdentifierUpdateTxOffsetLayout pins the encoder to the same
// literal payloads, so synthetic streams carry the on-air layout.
func TestAssembleIdentifierUpdateTxOffsetLayout(t *testing.T) {
	for _, tc := range idenUpTxOffsetCases {
		if tc.raw == 0x100 {
			continue // "no offset" has no Hz form; a 0 Hz offset is sent as $000.
		}
		got := AssembleIdentifierUpdate(IdentifierUpdate{
			ChannelID: 0, BandwidthHz: 12_500, SpacingHz: 6_250, TxOffsetHz: tc.wantHz, BaseHz: 851_006_250,
		})
		if want := idenUpPayload(tc.raw); got != want {
			t.Errorf("%s: payload % x, want % x", tc.name, got, want)
		}
	}
}
