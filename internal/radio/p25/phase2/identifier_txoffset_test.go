package phase2

import "testing"

// TestIdentifierUpdateTxOffsetIsSignMagnitude pins the MAC Identifier
// Update (opcode 0x7D, TIA-102.BBAD-A 3.22) Transmit Offset to the
// sign/magnitude field of TIA-102.AABC-D 2.3.35: bit 8 is the high/low
// flag (0 = SU transmit below SU receive), bits 7-0 the magnitude in
// 250 kHz units. Message bits per BBAD-A Figure 65: opcode 0-7, Channel
// Identifier 8-11, BW 12-20, Transmit Offset 21-29, Channel Spacing 30-39,
// Base Frequency 40-71. The old two's complement read gave +45 MHz for
// 0x0B4 and -34 MHz for 0x178.
func TestIdentifierUpdateTxOffsetIsSignMagnitude(t *testing.T) {
	cases := []struct {
		name   string
		raw    uint32
		wantHz int64
	}{
		{"800MHz_minus45", 0x0B4, -45_000_000},
		{"plus30", 0x178, 30_000_000},
		{"same_frequency", 0x000, 0},
		{"no_offset", 0x100, 0},
		{"largest_below", 0x0FF, -63_750_000},
		{"largest_above", 0x1FF, 63_750_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pdu := macMessage(t, 9, 0x7D,
				macField{8, 4, 1},
				macField{12, 9, 0x64},
				macField{21, 9, tc.raw},
				macField{30, 10, 0x32},
				macField{40, 32, 170_201_250},
			)
			u, ok := pdu.AsIdentifierUpdate()
			if !ok {
				t.Fatal("AsIdentifierUpdate !ok")
			}
			want := IdentifierUpdate{ChannelID: 1, BandwidthHz: 12_500, SpacingHz: 6_250, TxOffsetHz: tc.wantHz, BaseHz: 851_006_250}
			if u != want {
				t.Errorf("raw %#03x: got %+v, want %+v", tc.raw, u, want)
			}
			if tc.raw == 0x100 {
				return
			}
			if got := AssembleIdentifierUpdate(want); string(got[:]) != string(pdu.Payload) {
				t.Errorf("raw %#03x: AssembleIdentifierUpdate % x, want % x", tc.raw, got, pdu.Payload)
			}
		})
	}
}
