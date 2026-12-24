package lora

import (
	"math/rand"
	"testing"
)

// TestBandwidths2G4AreTheDatasheetValues pins the SX1280's four LoRa
// bandwidths to Semtech's table (SX1280/SX1281 datasheet Rev 3.2, Table
// 14-48: 1625.0, 812.5, 406.25, 203.125 kHz), which are its 52 MHz
// crystal over 32, 64, 128 and 256.
func TestBandwidths2G4AreTheDatasheetValues(t *testing.T) {
	want := map[Bandwidth]float64{BW203: 203.125, BW406: 406.25, BW812: 812.5, BW1625: 1625.0}
	for bw, khz := range want {
		if float64(bw) != khz*1000 {
			t.Errorf("%d Hz, want %g kHz", int(bw), khz)
		}
		if !bw.Is2G4() {
			t.Errorf("%d Hz is not reported as a 2.4 GHz bandwidth", int(bw))
		}
	}
	for i, div := range []int{256, 128, 64, 32} {
		if got := Bandwidths2G4[i]; int(got) != 52_000_000/div {
			t.Errorf("Bandwidths2G4[%d] = %d, want 52 MHz / %d", i, int(got), div)
		}
	}
	for _, bw := range []Bandwidth{BW125, BW250, BW500, 62_500, 812_000} {
		if bw.Is2G4() {
			t.Errorf("%d Hz reported as a 2.4 GHz bandwidth", int(bw))
		}
	}
}

// TestAutoLDRO2G4 is the SX1280's rule: the reduced-rate payload at SF11
// and SF12 at every bandwidth, never below (datasheet Rev 3.2, section
// 7.4.4.1: 4*(SF-2) bits per symbol "if SF > SF10", 4*SF for SF7 to SF10).
// The sub-GHz 16 ms rule gets SF11 wrong at all four bandwidths and SF12
// at all but 203.125 kHz.
func TestAutoLDRO2G4(t *testing.T) {
	for _, bw := range Bandwidths2G4 {
		for sf := MinSF; sf <= MaxSF; sf++ {
			if got, want := AutoLDRO(sf, bw), sf >= 11; got != want {
				t.Errorf("AutoLDRO(SF%d, %d Hz) = %v, want %v", sf, int(bw), got, want)
			}
		}
	}
	// The sub-GHz rule is unchanged.
	if AutoLDRO(11, BW250) || !AutoLDRO(11, BW125) || AutoLDRO(12, BW500) {
		t.Error("the sub-GHz 16 ms rule changed")
	}
}

// TestModDemod2G4 round-trips a frame at each 2.4 GHz bandwidth at SF11
// (reduced rate on both sides by the SX1280 rule) and SF9, and reports the
// bandwidth and the carrier offset in its terms.
func TestModDemod2G4(t *testing.T) {
	osf := DefaultOversample
	pl := []byte("2.4 GHz LoRa")
	for _, bw := range Bandwidths2G4 {
		for _, sf := range []int{9, 11} {
			iq := pad(LoRaModulate(pl, sf, 1, osf, bw, true, 0x12), 700, 700)
			f, ok := NewDemodulator(sf, osf, bw).DecodeFirst(iq)
			if !ok || !f.CRCOK || string(f.Payload) != string(pl) {
				t.Fatalf("SF%d at %d Hz: ok=%v crc=%v payload=%q", sf, int(bw), ok, f.CRCOK, f.Payload)
			}
			if f.BW != bw || f.LDRO != (sf >= 11) {
				t.Errorf("SF%d at %d Hz: frame BW %d LDRO %v", sf, int(bw), int(f.BW), f.LDRO)
			}
		}
	}
}

// TestSnap2G4 takes a rounded 2.4 GHz bandwidth for the exact one and
// leaves everything else alone.
func TestSnap2G4(t *testing.T) {
	for in, want := range map[Bandwidth]Bandwidth{
		812_000: BW812, 800_000: BW812, 1_600_000: BW1625, 203_000: BW203,
		200_000: BW203, 406_000: BW406, 400_000: BW406,
	} {
		if got, ok := Snap2G4(in); !ok || got != want {
			t.Errorf("Snap2G4(%d) = %d, %v; want %d, true", int(in), int(got), ok, int(want))
		}
	}
	for _, in := range []Bandwidth{BW203, BW406, BW812, BW1625, BW125, BW250, BW500, 62_500, 1_000_000} {
		if got, ok := Snap2G4(in); ok || got != in {
			t.Errorf("Snap2G4(%d) = %d, %v; want it unchanged", int(in), int(got), ok)
		}
	}
}

// TestParseHeaderLongInterleaving: a header whose checksum passes and
// whose coding rate is 5, 6 or 7 (the SX1280's long-interleaving codes) is
// recognised; it is not valid, since the payload cannot be decoded.
func TestParseHeaderLongInterleaving(t *testing.T) {
	for cr := 1; cr <= 7; cr++ {
		h := ParseHeader(encodeHeader(42, cr, true))
		li := cr >= 5
		if h.Valid == li || h.LongInterleaving != li || h.CR != cr || h.PayloadLen != 42 || !h.HasCRC {
			t.Errorf("CR %d: %+v", cr, h)
		}
	}
	// CR 0 is neither, and a header that fails its checksum is never
	// taken for long interleaving.
	if h := ParseHeader(encodeHeader(42, 0, true)); h.Valid || h.LongInterleaving {
		t.Errorf("CR 0: %+v", h)
	}
	bad := encodeHeader(42, 6, true)
	bad[4] ^= 1
	if h := ParseHeader(bad); h.Valid || h.LongInterleaving {
		t.Errorf("CR 6 with a broken checksum: %+v", h)
	}
}

// modulateLongInterleavingHeader builds a frame whose header names coding
// rate cr (5..7), followed by random payload symbols: the header block as
// the legacy format lays it out, which is all GopherTrunk reads of such a
// frame. Whether a real SX1280 lays out its long-interleaving header block
// this way is not tested on hardware yet.
func modulateLongInterleavingHeader(sf, osf, cr, payloadSyms int, rng *rand.Rand) []complex64 {
	nibs := encodeHeader(20, cr, true)
	for len(nibs) < firstBlockNibbles(sf) {
		nibs = append(nibs, uint8(rng.Intn(16)))
	}
	up, down := GenChirp(sf, osf, true), GenChirp(sf, osf, false)
	sps := len(up)
	var out []complex64
	for i := 0; i < PreambleSymbols; i++ {
		out = append(out, up...)
	}
	s0, s1 := syncSymbolValues(0x12)
	out = append(out, GenSymbolChirp(sf, osf, s0)...)
	out = append(out, GenSymbolChirp(sf, osf, s1)...)
	out = append(out, down...)
	out = append(out, down...)
	out = append(out, down[:sps/4]...)
	for _, v := range encodeBlock(nibs[:firstBlockNibbles(sf)], sf, sf-2, HeaderCR, true) {
		out = append(out, GenSymbolChirp(sf, osf, int(v))...)
	}
	for i := 0; i < payloadSyms; i++ {
		out = append(out, GenSymbolChirp(sf, osf, rng.Intn(1<<uint(sf)))...)
	}
	return out
}

// TestDecodeFromReportsLongInterleaving: such a frame comes back not ok,
// marked, with its coding rate, and the caller is told to resume past its
// header so the same frame is not found again on its preamble.
func TestDecodeFromReportsLongInterleaving(t *testing.T) {
	osf := DefaultOversample
	rng := rand.New(rand.NewSource(1))
	for _, cr := range []int{5, 6, 7} {
		iq := pad(modulateLongInterleavingHeader(9, osf, cr, 30, rng), 900, 900)
		m := NewDemodulator(9, osf, BW812)
		f, end, ok := m.DecodeFrom(iq, 0)
		if ok || !f.LongInterleaving || !f.HeaderOK || f.CR != cr || f.BW != BW812 {
			t.Fatalf("CR %d: ok=%v frame %+v", cr, ok, f)
		}
		headerEnd := 900 + (PreambleSymbols+4+HeaderSymbols)*m.SymbolLen()
		if end < headerEnd {
			t.Errorf("CR %d: resume at %d, want past the header block (%d)", cr, end, headerEnd)
		}
		if _, _, again := m.DecodeFrom(iq, end); again {
			t.Errorf("CR %d: a frame was decoded after the long-interleaving one", cr)
		}
	}
}
