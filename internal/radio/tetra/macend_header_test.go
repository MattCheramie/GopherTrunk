package tetra

import (
	"bytes"
	"testing"
)

// bitString turns a "0101 1..." literal (spaces ignored) into one bit per byte.
func bitString(s string) []byte {
	var out []byte
	for _, c := range s {
		switch c {
		case '0':
			out = append(out, 0)
		case '1':
			out = append(out, 1)
		}
	}
	return out
}

// TestMACEndHeaderPositionOfGrant pins the downlink MAC-END header against
// EN 300 392-2 Table 21.59 field by field, written out literally (not through
// macEndPDU): MAC PDU type 01, subtype 1, fill-bit indication, position of
// grant, length indication (6), slot-granting flag (+ 8-bit basic slot
// granting element when set), channel-allocation flag, TM-SDU. The reader used
// to omit the position-of-grant bit, so with the bit set it read the length
// indication, both flags and the payload start one bit early.
func TestMACEndHeaderPositionOfGrant(t *testing.T) {
	// 27 payload bits: a 5-octet (40-bit) PDU less the 13-bit header.
	payload := bitString("1011 0010 1110 0011 0101 1001 011")
	for _, tc := range []struct {
		name   string
		header string
		want   []byte
	}{
		{
			// type 01 | sub 1 | fill 0 | pos-grant 1 | LI 000101 (5 octets) | sg 0 | ca 0
			name:   "grant position set, no flags",
			header: "01 1 0 1 000101 0 0",
			want:   payload,
		},
		{
			// LI 000110 (6 octets = 48 bits) | sg 1 + 8-bit basic slot granting | ca 0:
			// 48 - 21 header bits = 27 payload bits.
			name:   "slot granting element present",
			header: "01 1 0 1 000110 1 10100101 0",
			want:   payload,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pdu := append(bitString(tc.header), tc.want...)
			// Whatever follows the PDU in the block (another PDU, block tail) is
			// outside the length indication and must not reach the TM-SDU.
			block := append(append([]byte{}, pdu...), bitString("1111 1111 1111 1111")...)
			got := macFragmentPayload(block)
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("payload = %v (%d bits), want %v (%d bits)", got, len(got), tc.want, len(tc.want))
			}
		})
	}
}
