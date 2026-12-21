package espsdr

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/cmplx"
	"slices"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

func TestStreamRates(t *testing.T) {
	want := []uint32{15_625, 31_250, 62_500, 125_000, 250_000}
	if got := StreamRates(); !slices.Equal(got, want) {
		t.Errorf("StreamRates = %v, want %v", got, want)
	}
	for _, r := range want {
		if !isStreamRate(r) {
			t.Errorf("%d is not a stream rate", r)
		}
	}
	for _, r := range []uint32{0, 100_000, 500_000, 1_000_000, 16_000_000, 7_812, 3} {
		if isStreamRate(r) {
			t.Errorf("%d taken as a stream rate", r)
		}
	}
	if streamBits(250_000) != 8 || streamBits(125_000) != 16 || streamBits(15_625) != 16 {
		t.Error("8 bits at 250 kS/s, 16 below it")
	}
	if streamShift(8) != 7 || streamShift(16) != 0 || streamShift(4) != 11 {
		t.Error("the firmware's default shift is 15 - bits, 0 for 16 bits")
	}
}

// TestStreamCapable: only an ESP32-S3, only on its native USB port.
func TestStreamCapable(t *testing.T) {
	s3 := Board{Identity: Identity{Family: "S3"}}
	cases := []struct {
		name string
		b    Board
		want bool
	}{
		{"S3 native USB (TRANSPORT)", func() Board { b := s3; b.HasTransport = true; return b }(), true},
		{"S3 UART (TRANSPORT)", func() Board {
			b := s3
			b.HasTransport, b.Transport = true, Transport{UART: true, Baud: 2_000_000}
			return b
		}(), false},
		{"S3 no TRANSPORT, USB Serial/JTAG", func() Board { b := s3; b.PortKind = serialport.KindUSBSerialJTAG; return b }(), true},
		{"S3 no TRANSPORT, macOS usbmodem", func() Board { b := s3; b.PortKind = serialport.KindNativeUSB; return b }(), true},
		{"S3 no TRANSPORT, bridge port", func() Board { b := s3; b.PortKind = serialport.KindUARTBridge; return b }(), false},
		{"C6 native USB", Board{Identity: Identity{Family: "C6"}, HasTransport: true}, false},
	}
	for _, c := range cases {
		if got := streamCapable(c.b); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestStreamTuning: the LO goes a quarter of the 16 MS/s ring (4 MHz)
// below the wanted centre in whole megahertz plus kilohertz; the remainder,
// under 500 Hz, is the host's mix. The crystal error scales the LO and the
// ring alike.
func TestStreamTuning(t *testing.T) {
	mhz, khz, cycles, err := streamTuning(2_440_123_456, 250_000, 0, 100, 6000)
	if err != nil || mhz != 2436 || khz != 123 {
		t.Fatalf("2440.123456 MHz: FREQ %d FOFS %d (%v), want 2436 and 123", mhz, khz, err)
	}
	if want := 456.0 / 250_000; math.Abs(cycles-want) > 1e-12 {
		t.Errorf("remainder %g cycles/sample, want %g", cycles, want)
	}

	// -1.07 ppm: the board's centre (LO + 4 MHz) is scaled by 1 - 1.07e-6.
	const ppm = -1.07
	const hz = 2_350_000_000
	mhz, khz, cycles, err = streamTuning(hz, 62_500, ppm, 100, 6000)
	if err != nil {
		t.Fatal(err)
	}
	scale := 1 + ppm*1e-6
	centre := (float64(mhz)*1e6 + float64(khz)*1e3 + 4e6) * scale
	if resid := hz - centre; math.Abs(resid) > 501 || math.Abs(cycles-resid/(62_500*scale)) > 1e-12 {
		t.Errorf("ppm %g: centre %.3f Hz leaves %.3f Hz, mixed as %g cycles/sample", ppm, centre, resid, cycles)
	}

	// Past the top of the range the offset needed is more than FOFS holds.
	if _, _, _, err := streamTuning(6_005_500_000, 250_000, 0, 100, 6000); err == nil {
		t.Error("an LO of 6001.5 MHz was accepted")
	}
}

// TestStreamSpurNote: the 20 MHz grid of the LO, and a crystal harmonic
// inside the band.
func TestStreamSpurNote(t *testing.T) {
	for _, c := range []struct {
		hz         uint64
		grid, harm bool
	}{
		{2_404_100_000, true, false},  // LO 2400.1 MHz: 100 kHz from the grid
		{2_444_000_000, true, false},  // LO 2440 MHz
		{2_404_300_000, false, false}, // LO 2400.3 MHz: 300 kHz away
		{2_440_050_000, false, true},  // 2440 MHz harmonic 50 kHz from the centre
		{2_350_600_000, false, false},
	} {
		mhz, khz, _, err := streamTuning(c.hz, 250_000, 0, 100, 6000)
		if err != nil {
			t.Fatal(err)
		}
		note := streamSpurNote(mhz, khz, c.hz, 250_000)
		if got := strings.Contains(note, "20 MHz grid"); got != c.grid {
			t.Errorf("%d Hz: grid note %v, want %v (%q)", c.hz, got, c.grid, note)
		}
		if got := strings.Contains(note, "harmonic"); got != c.harm {
			t.Errorf("%d Hz: harmonic note %v, want %v (%q)", c.hz, got, c.harm, note)
		}
	}
}

func TestParseIQSStart(t *testing.T) {
	mhz, err := parseIQSStart("IQS 16000000 64 8 7 2 2436", 64, 8, 7, 2)
	if err != nil || mhz != 2436 {
		t.Fatalf("good reply: %d %v", mhz, err)
	}
	for _, bad := range []string{
		"IQS 16000000 128 8 7 2 2436", // another decimation
		"IQS 40000000 64 8 7 2 2436",  // another ring
		"IQS 16000000 64 16 0 2 2436", // other bits
		"IQS 16000000 64 8 7 0 2436",  // mode 0
		"OK",
	} {
		if _, err := parseIQSStart(bad, 64, 8, 7, 2); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// iqsTestFrame builds an IQS1 frame by the table in docs/iq-stream.md
// upstream, independently of the decoder.
func iqsTestFrame(seq uint32, index uint64, bits, dec int, flags, gain byte, shift int, payload []byte) []byte {
	per := map[int]int{16: 4, 8: 2, 4: 1}[bits]
	h := make([]byte, 24)
	copy(h, "IQS1")
	binary.LittleEndian.PutUint32(h[4:], seq)
	binary.LittleEndian.PutUint64(h[8:], index)
	binary.LittleEndian.PutUint16(h[16:], uint16(len(payload)/per))
	h[18] = byte(bits)
	h[19] = flags
	binary.LittleEndian.PutUint16(h[20:], uint16(dec))
	h[22] = gain
	h[23] = byte(shift)
	f := append(h, payload...)
	return binary.LittleEndian.AppendUint32(f, crc32.ChecksumIEEE(f))
}

// TestDecodeIQS: each sample size, scaled so 16384 >> shift is full scale,
// and Q negated back.
func TestDecodeIQS(t *testing.T) {
	cases := []struct {
		bits, shift int
		payload     []byte
		want        []complex64
	}{
		// I 16384, held Q −8192 → (1, +0.5); I −4096, held Q 0.
		{16, 0, []byte{0x00, 0x40, 0x00, 0xe0, 0x00, 0xf0, 0x00, 0x00}, []complex64{complex(1, 0.5), complex(-0.25, 0)}},
		// shift 7: 128 is full scale. I 127, held Q −64 → (127/128, 0.5).
		{8, 7, []byte{0x7f, 0xc0}, []complex64{complex(127.0/128, 0.5)}},
		// shift 11: 8 is full scale. I −8 (low nibble 8), held Q −7
		// (high nibble 9) → (−1, 7/8).
		{4, 11, []byte{0x98}, []complex64{complex(-1, 0.875)}},
	}
	for _, c := range cases {
		raw := iqsTestFrame(0, 0, c.bits, 64, 0, 0, c.shift, c.payload)
		d := newIQSDecoder(c.bits, 64)
		ev := d.feed(raw)
		if len(ev) != 1 || ev[0].frame == nil {
			t.Fatalf("%d bits: %d events", c.bits, len(ev))
		}
		got := decodeIQS(ev[0].frame, nil)
		if !slices.Equal(got, c.want) {
			t.Errorf("%d bits: %v, want %v", c.bits, got, c.want)
		}
	}
}

// TestIQSDecoder: frames and the end report fed in any pieces, with noise
// on the line, a damaged frame, a frame of another format and a frame cut
// short by the end report.
func TestIQSDecoder(t *testing.T) {
	p := make([]byte, 8)
	for i := range p {
		p[i] = byte(i + 1)
	}
	good1 := iqsTestFrame(0, 37, 8, 64, 0, 42, 7, p)
	good2 := iqsTestFrame(1, 41, 8, 64, 2, 43, 7, p)
	damaged := iqsTestFrame(2, 45, 8, 64, 0, 0, 7, p)
	damaged[30] ^= 0x10
	other := iqsTestFrame(3, 49, 16, 64, 0, 0, 0, append(p, p...))
	cut := iqsTestFrame(4, 53, 8, 64, 0, 0, 7, p)[:20]
	end := []byte("IQSEND 0 0 3 4 5 6 7 8 9 10 11 1\n")

	var line []byte
	line = append(line, "junk\x00\xff"...)
	line = append(line, good1...)
	line = append(line, damaged...)
	line = append(line, good2...)
	line = append(line, other...)
	line = append(line, cut...)
	line = append(line, end...)
	line = append(line, "after"...)

	for _, piece := range []int{1, 7, len(line)} {
		d := newIQSDecoder(8, 64)
		var frames []*iqsFrame
		var got *SpectrumEnd
		for at := 0; at < len(line); at += piece {
			for _, ev := range d.feed(line[at:min(at+piece, len(line))]) {
				if ev.end != nil {
					got = ev.end
				} else {
					frames = append(frames, ev.frame)
				}
			}
			if got != nil {
				break
			}
		}
		if len(frames) != 2 || frames[0].Index != 37 || frames[1].Index != 41 ||
			frames[0].Gain != 42 || frames[1].Flags != IQSDropped || frames[1].Seq != 1 {
			t.Fatalf("pieces of %d: frames %+v", piece, frames)
		}
		if got == nil || got.Status != 0 || got.Fields[7] != 8 || !got.StoppedByHost() {
			t.Fatalf("pieces of %d: end %+v", piece, got)
		}
		if d.crcErrors < 3 {
			t.Errorf("pieces of %d: %d frames counted damaged, want the damaged, the other format and the cut one", piece, d.crcErrors)
		}
	}
}

// TestMixAtFollowsTheIndex: a stream mixed chunk by chunk, across a gap in
// its index, equals the same samples mixed in one piece at their indices.
func TestMixAtFollowsTheIndex(t *testing.T) {
	const cycles = 0.0123456
	whole := make([]complex64, 5000)
	for i := range whole {
		whole[i] = 1
	}
	mixAt(whole, cycles, 1_000_000)
	a := slices.Repeat([]complex64{1}, 1234)
	b := slices.Repeat([]complex64{1}, 5000-1234)
	mixAt(a, cycles, 1_000_000)
	mixAt(b, cycles, 1_000_000+1234)
	for i, s := range append(a, b...) {
		if cmplx.Abs(complex128(s-whole[i])) > 1e-5 {
			t.Fatalf("sample %d: %v, want %v", i, s, whole[i])
		}
	}
	// Sample n's phase is −2π·cycles·n.
	want := cmplx.Exp(complex(0, -2*math.Pi*math.Mod(cycles*1_000_000, 1)))
	if cmplx.Abs(complex128(whole[0])-want) > 1e-5 {
		t.Errorf("first sample %v, want %v", whole[0], want)
	}
}
