package phase1

import (
	"encoding/hex"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// tableFourRows is the (10,6,3) shortened Hamming generator matrix of
// TIA-102.BAAA-B §4.8 Table 4, transcribed as printed: six data bits then
// four parity bits per row.
var tableFourRows = [6]string{
	"1000001110",
	"0100001101",
	"0010001011",
	"0001000111",
	"0000100011",
	"0000011100",
}

// stdHamming10_6 encodes a 6-bit value (MSB first) with tableFourRows,
// independently of the package encoder: the codeword is the XOR of the
// rows whose data bit is set.
func stdHamming10_6(v byte) [10]byte {
	var cw [10]byte
	for i := 0; i < 6; i++ {
		if v>>(5-i)&1 == 0 {
			continue
		}
		for j := 0; j < 10; j++ {
			cw[j] ^= tableFourRows[i][j] - '0'
		}
	}
	return cw
}

// stdLCESField builds the 240-bit coded LC (k = 12) or ES (k = 16) field
// from content octets: hexbits MSB first (§4.4, §4.5), the RS encoders'
// systematic codeword, then tableFourRows per hexbit.
func stdLCESField(oct []byte, k int) []byte {
	bits := octetsToBits(oct)
	syms := make([]byte, k)
	for i := range syms {
		for j := 0; j < 6; j++ {
			syms[i] = syms[i]<<1 | bits[i*6+j]
		}
	}
	var cw []byte
	if k == 12 {
		var a [12]byte
		copy(a[:], syms)
		c := framing.EncodeRS24_12(a)
		cw = c[:]
	} else {
		var a [16]byte
		copy(a[:], syms)
		c := framing.EncodeRS24_16(a)
		cw = c[:]
	}
	field := make([]byte, 0, 240)
	for _, s := range cw {
		w := stdHamming10_6(s)
		field = append(field, w[:]...)
	}
	return field
}

func fieldToBlocks(field []byte) [LDULCESBlockCount][]byte {
	var b [LDULCESBlockCount][]byte
	for j := range b {
		b[j] = append([]byte(nil), field[j*LDULCESBlockBits:(j+1)*LDULCESBlockBits]...)
	}
	return b
}

func blocksToField(b [LDULCESBlockCount][]byte) []byte {
	var f []byte
	for _, x := range b {
		f = append(f, x...)
	}
	return f
}

func packBits(bits []byte) string {
	out := make([]byte, (len(bits)+7)/8)
	for i, b := range bits {
		out[i/8] |= (b & 1) << (7 - uint(i)%8)
	}
	return hex.EncodeToString(out)
}

func unpackBits(t *testing.T, s string, n int) []byte {
	t.Helper()
	raw, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	bits := make([]byte, n)
	for i := range bits {
		bits[i] = raw[i/8] >> (7 - uint(i)%8) & 1
	}
	return bits
}

// TestHamming10_6MatchesStandardTable pins the parity columns to
// TIA-102.BAAA-B §4.8 Table 4.
func TestHamming10_6MatchesStandardTable(t *testing.T) {
	for v := 0; v < 64; v++ {
		data := make([]byte, 6)
		for i := range data {
			data[i] = byte(v>>(5-i)) & 1
		}
		got := encodeHamming10_6(data)
		want := stdHamming10_6(byte(v))
		if string(got) != string(want[:]) {
			t.Fatalf("data %06b: codeword %v, Table 4 gives %v", v, got, want)
		}
	}
}

// TestHamming10_6SingleErrors: each of the 64 codewords of Table 4 decodes
// with no correction, and each of its ten single-bit errors comes back as
// that codeword's data with one correction.
func TestHamming10_6SingleErrors(t *testing.T) {
	for v := 0; v < 64; v++ {
		cw := stdHamming10_6(byte(v))
		if got, errs := decodeHamming10_6(cw[:]); errs != 0 || string(got) != string(cw[:6]) {
			t.Errorf("codeword %06b: data %v errs %d", v, got, errs)
		}
		for j := 0; j < 10; j++ {
			rx := cw
			rx[j] ^= 1
			if got, errs := decodeHamming10_6(rx[:]); errs != 1 || string(got) != string(cw[:6]) {
				t.Errorf("codeword %06b, bit %d flipped: data %v errs %d, want %v errs 1", v, j, got, errs, cw[:6])
			}
		}
	}
}

// Literal coded fields, built by stdLCESField (Table 4 + the RS
// encoders). The ES values are the decoded MI / ALGID / KID of the first
// LDU2 in testdata/adp_issue1187_ldus.json (a real ADP call); the capture
// file holds the decoded values and voice frames, not the coded LC/ES
// bits, so the coding itself is not from air.
var (
	literalLC = LinkControl{
		LCFormat:    LCOGroupVoiceChannelUser,
		TalkgroupID: 805,
		SourceID:    80902,
	}
	literalLCField = "0000000000000003325500132c0c64434007750d3cc8b7041c2d3f0b79b9"
	literalES      = EncryptionSync{
		MessageIndicator: [9]byte{0x84, 0x51, 0x8a, 0x2a, 0x63, 0x34, 0xe6, 0xe9, 0x00},
		AlgorithmID:      0xAA,
		KeyID:            1,
	}
	literalESField = "8485b190a82a26a33344e52e192400a9a0e0001cbf6c270497704a8d1023"
)

func TestLCESLiteralFields(t *testing.T) {
	lcOct := []byte{0, 0, 0, 0, 0x03, 0x25, 0x01, 0x3C, 0x06}
	if got := packBits(stdLCESField(lcOct, 12)); got != literalLCField {
		t.Fatalf("LC literal = %s, stdLCESField gives %s", literalLCField, got)
	}
	esOct := append(append([]byte(nil), literalES.MessageIndicator[:]...), 0xAA, 0x00, 0x01)
	if got := packBits(stdLCESField(esOct, 16)); got != literalESField {
		t.Fatalf("ES literal = %s, stdLCESField gives %s", literalESField, got)
	}
	if got := packBits(blocksToField(AssembleLinkControl(literalLC))); got != literalLCField {
		t.Errorf("AssembleLinkControl = %s, want %s", got, literalLCField)
	}
	if got := packBits(blocksToField(AssembleEncryptionSync(literalES))); got != literalESField {
		t.Errorf("AssembleEncryptionSync = %s, want %s", got, literalESField)
	}
	lc, errs, err := ParseLinkControl(fieldToBlocks(unpackBits(t, literalLCField, 240)))
	if err != nil || errs != 0 || lc != literalLC {
		t.Errorf("clean LC: %+v errs %d err %v", lc, errs, err)
	}
	es, errs, err := ParseEncryptionSync(fieldToBlocks(unpackBits(t, literalESField, 240)))
	if err != nil || errs != 0 || es != literalES {
		t.Errorf("clean ES: %+v errs %d err %v", es, errs, err)
	}
}

// realAirClearESField is the 240-bit LDU2 Encryption Sync field of a clear
// call as received off the air: 116 of the 123 LDU2s in recordings of five
// voice channels of a P25 Phase 1 system carried exactly these bits (the
// others had bit errors or were cut off at the end of a transmission). A
// clear ES is the same on every system (MI 0, ALGID 0x80, KID 0), so it
// names no radio, talkgroup or key. It is the transmitter's own coding:
// its Hamming and Reed-Solomon parity owe nothing to this package.
const realAirClearESField = "0000000000000000000000000000008380000000ae8b48b6499abd3c7f58"

// TestEncryptionSyncRealAirClearField: every Hamming word of the off-air
// field is a codeword of the table in use, the field decodes clean, and the
// assembler reproduces it bit for bit.
func TestEncryptionSyncRealAirClearField(t *testing.T) {
	field := unpackBits(t, realAirClearESField, 240)
	for w := 0; w < lcesSymbolCount; w++ {
		cw := field[w*10 : w*10+10]
		got := hamming10_6Parity(cw[0:6])
		want := cw[6]<<3 | cw[7]<<2 | cw[8]<<1 | cw[9]
		if got != want {
			t.Errorf("word %d %v: parity %04b from the table, %04b on the air", w, cw, got, want)
		}
	}
	clear := EncryptionSync{AlgorithmID: AlgorithmClear}
	es, errs, err := ParseEncryptionSync(fieldToBlocks(field))
	if err != nil || errs != 0 || es != clear {
		t.Errorf("off-air clear ES: %+v errs %d err %v", es, errs, err)
	}
	if got := packBits(blocksToField(AssembleEncryptionSync(clear))); got != realAirClearESField {
		t.Errorf("AssembleEncryptionSync(clear) = %s, on the air %s", got, realAirClearESField)
	}
}
