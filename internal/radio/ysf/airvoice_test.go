package ysf

import (
	"bufio"
	"encoding/hex"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	dmrvoice "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/voice"
)

// vfrVector is one line of testdata/vfr_op25_vectors.txt: the eight IMBE
// vectors OP25's encoder was given and the 144 on-air bits it produced.
type vfrVector struct {
	u   [8]uint16
	air [144]uint8
}

func loadVFRVectors(t *testing.T) []vfrVector {
	t.Helper()
	f, err := os.Open("testdata/vfr_op25_vectors.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []vfrVector
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fs := strings.Fields(line)
		if len(fs) != 9 || len(fs[8]) != 144 {
			t.Fatalf("malformed vector line %q", line)
		}
		var v vfrVector
		for i := 0; i < 8; i++ {
			n, err := strconv.ParseUint(fs[i], 16, 16)
			if err != nil {
				t.Fatal(err)
			}
			v.u[i] = uint16(n)
		}
		for i, c := range fs[8] {
			v.air[i] = uint8(c - '0')
		}
		out = append(out, v)
	}
	if len(out) < 5 {
		t.Fatalf("only %d vectors in the file", len(out))
	}
	return out
}

// frame is the 11-byte IMBE frame the eight vectors pack to: u0..u3 twelve
// bits each, u4..u6 eleven, u7 seven, most significant bit first.
func (v vfrVector) frame() []byte {
	out := make([]byte, 11)
	n := 0
	put := func(val uint16, bits int) {
		for i := bits - 1; i >= 0; i-- {
			if val>>uint(i)&1 != 0 {
				out[n/8] |= 0x80 >> uint(n%8)
			}
			n++
		}
	}
	for i := 0; i < 4; i++ {
		put(v.u[i], 12)
	}
	for i := 4; i < 7; i++ {
		put(v.u[i], 11)
	}
	put(v.u[7], 7)
	return out
}

// putVFR writes a vector's on-air bits into VCH j of a payload.
func putVFR(payload []uint8, j int, v vfrVector) {
	for n, b := range v.air {
		d := j*vfrVCHDibits + n/2
		if n%2 == 0 {
			payload[d] = payload[d]&1 | b<<1
		} else {
			payload[d] = payload[d]&2 | b
		}
	}
}

// TestDecodeVFRVoiceMatchesOP25Encoder pins the Voice FR voice layout end to
// end against frames OP25's own encoder laid on the air: the interleave, the
// order of the bits inside each FEC word, the scrambling of the last six
// words from the first, and the order of the 88 information bits.
func TestDecodeVFRVoiceMatchesOP25Encoder(t *testing.T) {
	vecs := loadVFRVectors(t)
	payload := make([]uint8, PayloadDibits)
	for j := 0; j < 5; j++ {
		putVFR(payload, j, vecs[j+1]) // five different frames
	}
	frames := DecodeVFRVoice(payload, false)
	if len(frames) != 5 {
		t.Fatalf("got %d voice frames, want 5", len(frames))
	}
	for j, fr := range frames {
		want := vecs[j+1].frame()
		if hex.EncodeToString(fr.Frame) != hex.EncodeToString(want) {
			t.Errorf("VCH %d: frame %x, want %x", j, fr.Frame, want)
		}
		if fr.Corrected != 0 || fr.Uncorrectable {
			t.Errorf("VCH %d: corrected=%d uncorrectable=%v on a clean frame", j, fr.Corrected, fr.Uncorrectable)
		}
	}
	// Every vector in the file, one at a time, in every VCH place.
	for i, v := range vecs {
		for j := 0; j < 5; j++ {
			p := make([]uint8, PayloadDibits)
			putVFR(p, j, v)
			got := DecodeVFRVoice(p, false)[j]
			if hex.EncodeToString(got.Frame) != hex.EncodeToString(v.frame()) {
				t.Errorf("vector %d in VCH %d: frame %x, want %x", i, j, got.Frame, v.frame())
			}
		}
	}
}

// TestDecodeVFRVoiceCorrectsErrors: three flipped bits in a Golay word and
// one in a Hamming word are corrected and counted, anywhere they fall on the
// air; the frame still decodes to OP25's vectors.
func TestDecodeVFRVoiceCorrectsErrors(t *testing.T) {
	vecs := loadVFRVectors(t)
	v := vecs[2]
	want := hex.EncodeToString(v.frame())
	// On-air positions of word bits, from the interleave: bit b of the
	// word-after-word layout is sent at the a with vfrVectorBit(a) == b.
	airOf := func(b int) int {
		for a := 0; a < 144; a++ {
			if vfrVectorBit(a) == b {
				return a
			}
		}
		t.Fatalf("no on-air bit for layout bit %d", b)
		return -1
	}
	for _, tc := range []struct {
		name string
		bits []int // layout bits to flip
	}{
		{"three in u0", []int{0, 11, 22}},
		{"three in u3", []int{69, 75, 91}},
		{"one in u5", []int{110}},
		{"u1, u2 and u4 together", []int{23, 30, 46, 60, 68, 100}},
	} {
		w := v
		for _, b := range tc.bits {
			w.air[airOf(b)] ^= 1
		}
		p := make([]uint8, PayloadDibits)
		putVFR(p, 1, w)
		got := DecodeVFRVoice(p, false)[1]
		if hex.EncodeToString(got.Frame) != want || got.Uncorrectable || got.Corrected != len(tc.bits) {
			t.Errorf("%s: frame %x (want %s), corrected=%d (want %d), uncorrectable=%v",
				tc.name, got.Frame, want, got.Corrected, len(tc.bits), got.Uncorrectable)
		}
	}
	// The seven bits of u7 have no FEC: a flipped one changes the frame
	// and nothing is counted.
	w := v
	w.air[airOf(140)] ^= 1
	p := make([]uint8, PayloadDibits)
	putVFR(p, 0, w)
	if got := DecodeVFRVoice(p, false)[0]; hex.EncodeToString(got.Frame) == want || got.Corrected != 0 {
		t.Errorf("a flipped u7 bit: frame unchanged=%v corrected=%d", hex.EncodeToString(got.Frame) == want, got.Corrected)
	}
}

// TestVFRInterleaveMatchesTheReferences holds the interleave generator to
// entries of the tables the references carry: dsdcc's (on-air bit to frame
// bit, the first two of its twelve rows and its last) and OP25's (frame bit
// to on-air bit, its first 26 entries and its last four). The whole table
// is held by TestDecodeVFRVoiceMatchesOP25Encoder, where any wrong entry
// moves a bit.
func TestVFRInterleaveMatchesTheReferences(t *testing.T) {
	dsdcc := map[int][]int{
		0:   {0, 24, 48, 72, 96, 120, 25, 1, 73, 49, 121, 97},
		12:  {2, 26, 50, 74, 98, 122, 27, 3, 75, 51, 123, 99},
		132: {22, 46, 70, 94, 118, 142, 47, 23, 95, 71, 143, 119},
	}
	for start, row := range dsdcc {
		for i, want := range row {
			if got := vfrVectorBit(start + i); got != want {
				t.Errorf("on-air bit %d goes to frame bit %d, dsdcc has %d", start+i, got, want)
			}
		}
	}
	op25 := []int{0, 7, 12, 19, 24, 31, 36, 43, 48, 55, 60, 67, 72, 79, 84, 91, 96, 103, 108, 115, 120, 127, 132, 139, 1, 6}
	for frameBit, air := range op25 {
		if got := vfrVectorBit(air); got != frameBit {
			t.Errorf("frame bit %d comes from on-air bit %d in OP25; the generator sends that bit to %d", frameBit, air, got)
		}
	}
	seen := make(map[int]bool)
	for a := 0; a < 144; a++ {
		b := vfrVectorBit(a)
		if b < 0 || b > 143 || seen[b] {
			t.Fatalf("not a permutation: on-air bit %d goes to %d", a, b)
		}
		seen[b] = true
	}
}

// TestDecodeVFRVoiceSubHeader: the first frame of a Voice FR transmission
// (frame 0 of a frame total of 1) holds a data channel where the first three
// voice frames would be, and two voice frames in the places of the last two
// (byte offsets 54 and 72 of the payload in MMDVMHost's
// processVoiceFRModeAudio2).
func TestDecodeVFRVoiceSubHeader(t *testing.T) {
	vecs := loadVFRVectors(t)
	payload := make([]uint8, PayloadDibits)
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 216; i++ { // the data channel and the reserved dibits
		payload[i] = uint8(rng.Intn(4))
	}
	putVFR(payload, 3, vecs[3])
	putVFR(payload, 4, vecs[4])
	if 3*vfrVCHDibits != 54*4 || 4*vfrVCHDibits != 72*4 {
		t.Fatal("VCHs 3 and 4 are not at payload bytes 54 and 72")
	}
	frames := DecodeVFRVoice(payload, true)
	if len(frames) != 2 {
		t.Fatalf("sub header frame gave %d voice frames, want 2", len(frames))
	}
	for i, v := range []vfrVector{vecs[3], vecs[4]} {
		if hex.EncodeToString(frames[i].Frame) != hex.EncodeToString(v.frame()) {
			t.Errorf("sub header voice frame %d: %x, want %x", i, frames[i].Frame, v.frame())
		}
	}

	for _, tc := range []struct {
		f    AirFICH
		want bool
	}{
		{AirFICH{FI: AirFIComms, DT: AirDTVoiceFR, FT: 1, FN: 0}, true},
		{AirFICH{FI: AirFIComms, DT: AirDTVoiceFR, FT: 1, FN: 1}, false},
		{AirFICH{FI: AirFIComms, DT: AirDTVoiceFR, FT: 0, FN: 0}, false}, // OP25's transmitter
		{AirFICH{FI: AirFIComms, DT: AirDTVoiceFR, FT: 7, FN: 0}, false},
		{AirFICH{FI: AirFIComms, DT: AirDTVDMode2, FT: 1, FN: 0}, false},
		{AirFICH{FI: AirFIHeader, DT: AirDTVoiceFR, FT: 1, FN: 0}, false},
	} {
		if got := VFRSubHeader(tc.f); got != tc.want {
			t.Errorf("VFRSubHeader(%+v) = %v, want %v", tc.f, got, tc.want)
		}
	}
	if DecodeVFRVoice(payload[:100], false) != nil {
		t.Error("a short payload decoded")
	}
}

// dmrSilenceBits is YSF2DMR's DMR_SILENCE, the 9 on-air bytes of an AMBE+2
// silence frame as DMR carries it (and, per dsdcc and DSD-FME, as a V/D
// mode 1 VCH carries it).
func dmrSilenceBits(t *testing.T) []byte {
	t.Helper()
	b, _ := hex.DecodeString("b9e88152617300" + "2a6b")
	bits := make([]byte, 72)
	for i := range bits {
		bits[i] = (b[i/8] >> uint(7-i%8)) & 1
	}
	return bits
}

// putVD1 writes a 72-bit AMBE+2 frame into VCH j of a V/D mode 1 payload:
// the 36 dibits after the j-th 36-dibit data channel (dsdcc processVD1:
// VCH(0) at payload dibits 36..71, VCH(1) at 108..143, and so on).
func putVD1(payload []uint8, j int, bits []byte) {
	off := []int{36, 108, 180, 252, 324}[j]
	for k := 0; k < 36; k++ {
		payload[off+k] = bits[2*k]<<1 | bits[2*k+1]
	}
}

// TestDecodeVD1VoiceMatchesDMRSilence ties V/D mode 1 to the same reference
// pair as V/D mode 2: the silence frame YSF2DMR carries as DMR_SILENCE,
// placed in each of the five voice channels, decodes to the 49 bits its
// YSF_SILENCE decodes to as a V/D mode 2 voice channel.
func TestDecodeVD1VoiceMatchesDMRSilence(t *testing.T) {
	silence := dmrSilenceBits(t)
	payload := make([]uint8, PayloadDibits)
	rng := rand.New(rand.NewSource(11))
	for i := range payload { // the data channels hold anything
		payload[i] = uint8(rng.Intn(4))
	}
	for j := 0; j < 5; j++ {
		putVD1(payload, j, silence)
	}
	frames := DecodeVD1Voice(payload)
	if len(frames) != 5 {
		t.Fatalf("got %d voice frames, want 5", len(frames))
	}

	// What V/D mode 2 makes of the same silence frame.
	ysfSilence, _ := hex.DecodeString("7bb28e4336e4a23978493368" + "33")
	vd2 := make([]uint8, PayloadDibits)
	for i := 0; i < vd2VCHBits; i++ {
		b := (ysfSilence[i/8] >> uint(7-i%8)) & 1
		n := vd2FirstVCH + i
		vd2[n/2] |= b << uint(1-n%2)
	}
	want := DecodeVD2Voice(vd2)[0].Info
	for j, fr := range frames {
		if string(fr.Info) != string(want) || fr.Corrected != 0 {
			t.Errorf("VCH %d: info %v corrected=%d\nwant %v", j, fr.Info, fr.Corrected, want)
		}
	}
	if DecodeVD1Voice(payload[:100]) != nil {
		t.Error("a short payload decoded")
	}
}

// TestDecodeVD1VoiceFramesInOrder: five different frames come back from
// their own voice channels, in order, with channel errors corrected and
// counted. The frames are built with the DMR encoder, which real DMR air
// pins; the test's own content is where a V/D mode 1 frame keeps them.
func TestDecodeVD1VoiceFramesInOrder(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	payload := make([]uint8, PayloadDibits)
	for i := range payload {
		payload[i] = uint8(rng.Intn(4))
	}
	var infos [5][]byte
	for j := range infos {
		info := make([]byte, 49)
		for i := range info {
			info[i] = uint8(rng.Intn(2))
		}
		infos[j] = info
		bits, err := dmrvoice.EncodeAMBEFrame(info)
		if err != nil {
			t.Fatal(err)
		}
		putVD1(payload, j, bits)
	}
	frames := DecodeVD1Voice(payload)
	if len(frames) != 5 {
		t.Fatalf("got %d voice frames, want 5", len(frames))
	}
	for j, fr := range frames {
		if string(fr.Info) != string(infos[j]) || fr.Corrected != 0 {
			t.Errorf("VCH %d: wrong frame or corrected=%d on a clean frame", j, fr.Corrected)
		}
	}

	// A flipped dibit bit in voice channel 2 that lands in a Golay word is
	// corrected there and nowhere else. Bit 0 of the frame is in C0 (the
	// DMR schedule starts in its first word).
	payload[180] ^= 2
	frames = DecodeVD1Voice(payload)
	for j, fr := range frames {
		want := 0
		if j == 2 {
			want = 1
		}
		if string(fr.Info) != string(infos[j]) || fr.Corrected != want {
			t.Errorf("after one error in VCH 2: VCH %d corrected=%d (want %d), frame intact=%v",
				j, fr.Corrected, want, string(fr.Info) == string(infos[j]))
		}
	}
}

// TestEncodeVFRVoiceMatchesOP25Encoder holds the test-side Voice FR encoder
// to OP25's: the same eight vectors give the same 144 on-air bits.
func TestEncodeVFRVoiceMatchesOP25Encoder(t *testing.T) {
	vecs := loadVFRVectors(t)
	for i := 0; i+5 <= len(vecs); i++ {
		var frames [5][]byte
		for j := range frames {
			frames[j] = vecs[i+j].frame()
		}
		payload, err := EncodeVFRVoice(frames, false)
		if err != nil {
			t.Fatal(err)
		}
		for j := range frames {
			for n, want := range vecs[i+j].air {
				d := payload[j*vfrVCHDibits+n/2]
				if got := d >> uint(1-n%2) & 1; got != want {
					t.Fatalf("vector %d in VCH %d: on-air bit %d is %d, OP25 sends %d", i+j, j, n, got, want)
				}
			}
		}
		// The sub header frame keeps the last two in place and decodes
		// to them.
		sub, err := EncodeVFRVoice(frames, true)
		if err != nil {
			t.Fatal(err)
		}
		got := DecodeVFRVoice(sub, true)
		if len(got) != 2 || hex.EncodeToString(got[0].Frame) != hex.EncodeToString(frames[3]) ||
			hex.EncodeToString(got[1].Frame) != hex.EncodeToString(frames[4]) {
			t.Fatalf("sub header round trip from vector %d: %d frames", i, len(got))
		}
	}
	if _, err := EncodeVFRVoice([5][]byte{{1, 2, 3}}, false); err == nil {
		t.Error("a short frame encoded")
	}
}

// TestEncodeVD1VoiceRoundTrip: the test-side V/D mode 1 encoder places the
// frames where DecodeVD1Voice (held to the references above) reads them.
func TestEncodeVD1VoiceRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	var infos [5][]byte
	for j := range infos {
		infos[j] = make([]byte, 49)
		for i := range infos[j] {
			infos[j][i] = uint8(rng.Intn(2))
		}
	}
	payload, err := EncodeVD1Voice(infos)
	if err != nil {
		t.Fatal(err)
	}
	frames := DecodeVD1Voice(payload)
	if len(frames) != 5 {
		t.Fatalf("got %d frames", len(frames))
	}
	for j, fr := range frames {
		if string(fr.Info) != string(infos[j]) || fr.Corrected != 0 {
			t.Errorf("VCH %d: wrong frame, or corrected=%d", j, fr.Corrected)
		}
	}
	// No long run of one symbol in the data channels.
	run, longest := 1, 1
	for i := 1; i < len(payload); i++ {
		if payload[i] == payload[i-1] {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 1
		}
	}
	if longest > 8 {
		t.Errorf("a run of %d identical symbols in the synthetic frame", longest)
	}
}
